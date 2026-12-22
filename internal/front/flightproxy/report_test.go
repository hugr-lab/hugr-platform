package flightproxy

import (
	"context"
	"io"
	"log/slog"
	"math"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/hugr-lab/hugr-platform/internal/front/fleet"
	"github.com/hugr-lab/hugr-platform/internal/front/fronttest"
	"github.com/hugr-lab/hugr-platform/internal/front/metrics"
	"github.com/hugr-lab/hugr-platform/internal/front/report"
)

// reported is a front with a destination of its own.
func reported(t *testing.T, nodes ...fleet.Node) (*rig, *fronttest.Collector, func()) {
	t.Helper()
	c := fronttest.NewCollector(t)
	ctx, cancel := context.WithCancel(context.Background())
	d := &report.Destination{Endpoint: c.Server.URL, CAFile: c.CAFile(t)}
	a, done := d.Start(ctx, "front-1", report.Bridge{Gatherer: metrics.Registry(), Started: time.Now()},
		slog.New(slog.DiscardHandler))
	stop := func() { cancel(); <-done }
	t.Cleanup(stop)
	fronttest.Eventually(t, "the destination", func() bool { return len(c.Logs("front.start")) == 1 })
	f := fleet.New()
	f.Set(fleet.NewView(nodes))
	p := &Proxy{Fleet: f, Namespace: "hugr", NoNodeWait: 100 * time.Millisecond, Insecure: true,
		Report: &report.Reporter{Audit: a}}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := p.Server(nil)
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(srv.Stop)
	conn, err := grpc.NewClient(l.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.ForceCodecV2(codec{direction: "in"}), grpc.MaxCallRecvMsgSize(math.MaxInt32)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return &rig{fleet: f, conn: conn}, c, stop
}

const sampled = "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"

// TestTrace: a sampled traceparent makes the front's span its child, and the node is sent the front's.
func TestTrace(t *testing.T) {
	var got metadata.MD
	n := startNode(t, "a", func(n *fakeNode, name string, first []string, s grpc.ServerStream) error {
		got, _ = metadata.FromIncomingContext(s.Context())
		return ok(n, name, first, s)
	})
	r, c, stop := reported(t, member(n, "g", true, true))
	call := func(md metadata.MD) string {
		t.Helper()
		if a := r.call(t, "GetFlightInfo", md, "SELECT 'statement-secret'"); a.err != nil {
			t.Fatal(a.err)
		}
		return strings.Join(got.Get("traceparent"), "|")
	}
	one := call(metadata.Pairs("traceparent", sampled, "authorization", "Bearer token-secret"))
	if !strings.HasPrefix(one, sampled[:36]) || one == sampled || !strings.HasSuffix(one, "-01") {
		t.Errorf("the node was sent %q", one)
	}
	unsampled := sampled[:len(sampled)-1] + "0"
	if sent := call(metadata.Pairs("traceparent", unsampled)); sent != unsampled {
		t.Errorf("an unsampled trace was sent on as %q", sent)
	}
	if sent := call(metadata.Pairs("traceparent", "not a trace")); sent != "" {
		t.Errorf("a malformed trace was sent on as %q", sent)
	}
	if sent := call(metadata.Pairs("traceparent", sampled, "traceparent", sampled)); sent != "" {
		t.Errorf("two traces were sent on as %q", sent)
	}
	if sent := call(nil); sent != "" {
		t.Errorf("the front started a trace: %q", sent)
	}
	stop()
	spans := c.Spans()
	if len(spans) != 1 || spans[0].Name != "hugr.front flight GetFlightInfo" {
		t.Fatalf("spans: %v", spans)
	}
	if string(spans[0].ParentSpanId) != "\xb7\xad\x6b\x71\x69\x20\x33\x31" {
		t.Errorf("the span is not the client's child: %x", spans[0].ParentSpanId)
	}
	if strings.Contains(c.Text(), "secret") {
		t.Error("a token or a statement is in the telemetry")
	}
}

func count(outcome string) float64 {
	return testutil.ToFloat64(metrics.Calls.WithLabelValues("flight", outcome))
}

// TestCutAndRefused: an answer whose connection goes is cut; one the node ends with an error of its own is not.
func TestCutAndRefused(t *testing.T) {
	var n *fakeNode
	n = startNode(t, "a", func(_ *fakeNode, name string, _ []string, s grpc.ServerStream) error {
		if err := send(s, "the first rows"); err != nil {
			return err
		}
		if name == "DoGet" {
			time.Sleep(200 * time.Millisecond) // the first rows are with the client
			go n.srv.Stop()                    // every connection closed, no trailers
			<-s.Context().Done()
			return nil
		}
		return status.Error(codes.Unavailable, "the node's own error")
	})
	r, c, _ := reported(t, member(n, "g", true, true))
	cut, good := count(report.AnswerCut), count(report.Seated)
	if a := r.call(t, "DoAction", nil, "x"); status.Code(a.err) != codes.Unavailable {
		t.Fatalf("the node's error: %v", a.err)
	}
	if count(report.AnswerCut) != cut || count(report.Seated) != good+1 {
		t.Error("a node's own error is counted as a cut answer")
	}
	if a := r.call(t, "DoGet", nil, "x"); a.err == nil || len(a.messages) != 1 {
		t.Fatalf("the cut answer: %+v", a)
	}
	fronttest.Eventually(t, "the record", func() bool { return len(c.Logs("front.call failed")) == 1 })
	if count(report.AnswerCut) != cut+1 {
		t.Error("the cut answer is not counted once")
	}
}

// TestClientGone: a client that leaves in the middle of a stream is no failure.
func TestClientGone(t *testing.T) {
	n := startNode(t, "a", func(_ *fakeNode, _ string, _ []string, s grpc.ServerStream) error {
		for send(s, "rows") == nil && s.Context().Err() == nil {
			time.Sleep(time.Millisecond)
		}
		return nil
	})
	r, c, _ := reported(t, member(n, "g", true, true))
	before := count(report.ClientGone)
	ctx, cancel := context.WithCancel(context.Background())
	s, err := r.conn.NewStream(ctx, &grpc.StreamDesc{ServerStreams: true, ClientStreams: true}, service+"DoGet")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SendMsg(&frame{}); err != nil && err != io.EOF {
		t.Fatal(err)
	}
	_ = s.CloseSend()
	var f frame
	if err := s.RecvMsg(&f); err != nil {
		t.Fatal(err)
	}
	f.free()
	cancel()
	fronttest.Eventually(t, "the client counted as gone", func() bool { return count(report.ClientGone) == before+1 })
	if len(c.Logs("front.call")) != 0 {
		t.Error("a record of a client that left")
	}
}

// TestNodeDiesBeforeItsAnswer: the node goes while it works on a statement, its header sent or not.
func TestNodeDiesBeforeItsAnswer(t *testing.T) {
	for _, header := range []bool{false, true} {
		var n *fakeNode
		n = startNode(t, "a", func(_ *fakeNode, _ string, _ []string, s grpc.ServerStream) error {
			if header {
				_ = s.SendHeader(metadata.Pairs("x", "y"))
			}
			time.Sleep(100 * time.Millisecond)
			go n.srv.Stop()
			<-s.Context().Done()
			return nil
		})
		r, c, _ := reported(t, member(n, "g", true, true))
		before := count(report.UpstreamError)
		a := r.call(t, "DoGet", nil, "x")
		if status.Code(a.err) != codes.Unavailable || strings.Contains(a.err.Error(), "127.0.0.1") {
			t.Errorf("header %v: the client was told %v", header, a.err)
		}
		if count(report.UpstreamError) != before+1 {
			t.Errorf("header %v: not counted as a node that did not answer", header)
		}
		fronttest.Eventually(t, "the record", func() bool { return len(c.Logs("front.call failed")) == 1 })
	}
}

// TestFrontStops: a call the front itself cuts is not a client that left.
func TestFrontStops(t *testing.T) {
	n := startNode(t, "a", func(_ *fakeNode, _ string, _ []string, s grpc.ServerStream) error {
		for send(s, "rows") == nil && s.Context().Err() == nil {
			time.Sleep(time.Millisecond)
		}
		return nil
	})
	said := &report.Reporter{}
	f := fleet.New()
	f.Set(fleet.NewView([]fleet.Node{member(n, "g", true, true)}))
	p := &Proxy{Fleet: f, Namespace: "hugr", NoNodeWait: 100 * time.Millisecond, Insecure: true, Report: said}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := p.Server(nil)
	go func() { _ = srv.Serve(l) }()
	conn, err := grpc.NewClient(l.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.ForceCodecV2(codec{direction: "in"})))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	s, err := conn.NewStream(context.Background(), &grpc.StreamDesc{ServerStreams: true, ClientStreams: true}, service+"DoGet")
	if err != nil {
		t.Fatal(err)
	}
	_ = s.SendMsg(&frame{})
	_ = s.CloseSend()
	var got frame
	if err := s.RecvMsg(&got); err != nil {
		t.Fatal(err)
	}
	got.free()
	stopped, gone := count(report.FrontStopped), count(report.ClientGone)
	said.Cut()
	srv.Stop()
	said.Ended(5 * time.Second)
	if count(report.FrontStopped) != stopped+1 || count(report.ClientGone) != gone {
		t.Error("the front's own cut is not counted as its own")
	}
}
