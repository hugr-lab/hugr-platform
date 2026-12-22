package quackproxy

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/hugr-lab/hugr-platform/internal/audit"
	"github.com/hugr-lab/hugr-platform/internal/front/fleet"
	"github.com/hugr-lab/hugr-platform/internal/front/metrics"
	"github.com/hugr-lab/hugr-platform/internal/front/report"
)

type records struct {
	mu   sync.Mutex
	seen []audit.Event
}

func (r *records) take() []audit.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.seen
	r.seen = nil
	return out
}

func reported(t *testing.T, nodes ...fleet.Node) (*records, string) {
	t.Helper()
	a := audit.NewFor(logr.Discard(), nil, "x", "x")
	seen := &records{}
	a.Tap(func(e audit.Event, _ uint64) {
		seen.mu.Lock()
		seen.seen = append(seen.seen, e)
		seen.mu.Unlock()
	})
	f := fleet.New()
	f.Set(fleet.NewView(nodes))
	p := &Proxy{Fleet: f, Namespace: "hugr", NoNodeWait: 100 * time.Millisecond, Insecure: true,
		Report: &report.Reporter{Audit: a}}
	srv := httptest.NewServer(p.Handler())
	t.Cleanup(srv.Close)
	return seen, srv.URL
}

// counted waits until one more call ended so.
func counted(t *testing.T, outcome string, before float64) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if got := testutil.ToFloat64(metrics.Calls.WithLabelValues("quack", outcome)); got == before+1 {
			return
		} else if time.Now().After(deadline) {
			t.Fatalf("%s counted %v, want %v", outcome, got, before+1)
		}
	}
}

// TestAnswerCut: the node's connection goes in the middle of its answer.
func TestAnswerCut(t *testing.T) {
	n := startNode(t, "a", func(w http.ResponseWriter, _ []byte) {
		_, _ = w.Write(bytes.Repeat([]byte("x"), 1<<20))
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	})
	seen, front := reported(t, member(n, "g", true, true))
	before := testutil.ToFloat64(metrics.Calls.WithLabelValues("quack", report.AnswerCut))
	routed := testutil.ToFloat64(metrics.Calls.WithLabelValues("quack", report.Routed))
	resp, err := client.Post(front+"/quack", "application/octet-stream", bytes.NewReader(corpus(t, "request_fetch")))
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if err == nil {
		t.Error("the client was told the answer is whole")
	}
	counted(t, report.AnswerCut, before)
	if got := testutil.ToFloat64(metrics.Calls.WithLabelValues("quack", report.Routed)); got != routed {
		t.Error("a cut answer is counted as a good one too")
	}
	e := seen.take()
	if len(e) != 1 || e[0].Kind != "front.call" || e[0].Outcome != audit.Failed || e[0].ReasonCode != report.AnswerCut ||
		e[0].Node != "a" {
		t.Errorf("the record: %+v", e)
	}
}

// TestClientGone: the client leaves in the middle of an answer; nothing went wrong in the platform.
func TestClientGone(t *testing.T) {
	left := make(chan struct{})
	n := startNode(t, "a", func(w http.ResponseWriter, _ []byte) {
		for {
			if _, err := w.Write(bytes.Repeat([]byte("x"), 1<<20)); err != nil {
				return
			}
			select {
			case <-left:
				time.Sleep(10 * time.Millisecond)
			default:
			}
		}
	})
	seen, front := reported(t, member(n, "g", true, true))
	before := testutil.ToFloat64(metrics.Calls.WithLabelValues("quack", report.ClientGone))
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, front+"/quack", bytes.NewReader(corpus(t, "request_fetch")))
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.CopyN(io.Discard, resp.Body, 1<<20)
	cancel()
	close(left)
	_ = resp.Body.Close()
	counted(t, report.ClientGone, before)
	if e := seen.take(); len(e) != 0 {
		t.Errorf("a record of a client that left: %+v", e)
	}
}

// TestRecordsSayNoSecret: every way a call goes wrong, with what a client sends in it.
func TestRecordsSayNoSecret(t *testing.T) {
	gone := startNode(t, "a", ok("a"))
	m := member(gone, "g", true, true)
	gone.srv.Close()
	seen, front := reported(t, m)
	for _, body := range [][]byte{corpus(t, "request_fetch"), corpus(t, "request_connect"), []byte("not a message sk-1")} {
		resp, _ := post(t, front, body, "Cookie", "acl_node=a; x=cookie-secret", "Authorization", "Bearer token-secret")
		_ = resp.Body.Close()
	}
	events := seen.take()
	if len(events) < 3 {
		t.Fatalf("%d records", len(events))
	}
	for _, e := range events {
		var text strings.Builder
		fmt.Fprintf(&text, "%+v", e)
		for _, secret := range []string{"secret", "sk-1", "127.0.0.1"} {
			if strings.Contains(text.String(), secret) {
				t.Errorf("%q in %s", secret, text.String())
			}
		}
	}
}

// TestNodeLost: the node of a client's connection leaves the fleet; the next message is answered by another, and the
// loss is a record that quotes nothing of the client's.
func TestNodeLost(t *testing.T) {
	other := startNode(t, "b", ok("b"))
	seen, front := reported(t, member(other, "g", true, true))
	before := testutil.ToFloat64(metrics.Calls.WithLabelValues("quack", report.UnknownLabel))
	resp, _ := post(t, front, corpus(t, "request_fetch"), "Cookie", "acl_node=lost-node")
	_ = resp.Body.Close()
	counted(t, report.UnknownLabel, before)
	e := seen.take()
	if len(e) != 1 || e[0].Outcome != audit.Refused || e[0].ReasonCode != report.UnknownLabel || e[0].Node != "b" {
		t.Fatalf("the record: %+v", e)
	}
	if strings.Contains(fmt.Sprintf("%+v", e[0]), "lost-node") {
		t.Error("the record quotes the client's cookie")
	}
}

// TestNoNodeNamesItsGroup: a group with no node is named in the record, as the node that sent the client there named it.
func TestNoNodeNamesItsGroup(t *testing.T) {
	n := startNode(t, "a", func(w http.ResponseWriter, _ []byte) {
		w.Header().Set("x-acl-resource-groups", "etl")
		_, _ = w.Write(errorAnswer(`acl: this node serves resource group "g" - your roles are served by "etl"`))
	})
	seen, front := reported(t, member(n, "g", true, true))
	resp, _ := post(t, front, corpus(t, "request_connect"))
	_ = resp.Body.Close()
	events := seen.take()
	if len(events) != 2 || events[0].Kind != "front.reseat" || events[1].ReasonCode != report.NoNode ||
		events[1].Group != "etl" {
		t.Errorf("the records: %+v", events)
	}
}
