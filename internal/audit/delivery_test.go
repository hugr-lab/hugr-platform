package audit

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/hugr-lab/hugr-platform/api/v1alpha1"
)

// kinds are the kinds received, in order (a body is the kind and how it ended).
func kinds(c *fakeCollector) string {
	return strings.ReplaceAll(strings.Join(c.bodies(), ","), " "+string(Done), "")
}

func arrived(t *testing.T, a *Auditor, c *fakeCollector, want string) {
	t.Helper()
	eventually(t, want+" arrive", func() bool { return len(c.bodies()) >= strings.Count(want, ",")+1 })
	if got := kinds(c); got != want {
		t.Errorf("arrived %s, want %s", got, want)
	}
	if st := a.State(); !st.Healthy || st.Dropped != 0 {
		t.Errorf("state: %+v", st)
	}
}

// the operator writes the CA bundle's ConfigMap as it starts, maybe after the watcher's first look: what is recorded
// meanwhile (the extension store's first fetches) waits for the bundle, and none of it is lost
func TestRecordsWaitForTheCABundle(t *testing.T) {
	c := newCollector(t)
	p := &v1alpha1.HugrPlatform{ObjectMeta: metav1.ObjectMeta{Name: "hugr", Namespace: "hugr"}}
	p.Spec.Telemetry = &v1alpha1.TelemetrySpec{Endpoint: c.server.URL + "/otlp"}
	p.Spec.CABundle = &v1alpha1.CABundleSpec{ConfigMapRef: v1alpha1.ConfigMapKeyRef{Name: "bundle", Key: "ca.crt"}}
	api := fake.NewClientBuilder().Build()
	a := New(logr.Discard(), nil)
	w := &Watcher{Auditor: a, Direct: api, Log: logr.Discard(),
		Platform: func(context.Context) (*v1alpha1.HugrPlatform, error) { return p, nil }}
	run(t, a)
	ctx := context.Background()

	a.Emit(ctx, Event{Kind: "before.the.first.look"})
	w.once(ctx)
	a.Emit(ctx, Event{Kind: "no.bundle"})
	if st := a.State(); st.Healthy || !strings.Contains(st.LastError, "CA bundle is not written yet") {
		t.Errorf("state without the bundle: %+v", st)
	}
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "bundle", Namespace: "hugr"}}
	if err := api.Create(ctx, cm); err != nil {
		t.Fatal(err)
	}
	w.once(ctx) // there, without its key
	a.Emit(ctx, Event{Kind: "no.key"})
	cm.Data = map[string]string{"ca.crt": string(c.ca())}
	if err := api.Update(ctx, cm); err != nil {
		t.Fatal(err)
	}
	w.once(ctx)
	arrived(t, a, c, "before.the.first.look,no.bundle,no.key")

	// a bundle gone later changes nothing: the destination stays
	if err := api.Delete(ctx, cm); err != nil {
		t.Fatal(err)
	}
	w.once(ctx)
	a.Emit(ctx, Event{Kind: "bundle.gone"})
	arrived(t, a, c, "before.the.first.look,no.bundle,no.key,bundle.gone")
}

// a destination whose certificate is not trusted yet: the state says so, and the record goes once it is
func TestRecordsWaitForATrustedCertificate(t *testing.T) {
	c := newCollector(t)
	a := New(logr.Discard(), nil)
	run(t, a)
	cfg := c.config()
	cfg.CA = nil
	if err := a.Configure(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	a.Emit(context.Background(), Event{Kind: "drain"})
	eventually(t, "the state names the certificate", func() bool {
		return strings.HasPrefix(a.State().LastError, "the destination's certificate is not signed")
	})
	if err := a.Configure(context.Background(), c.config()); err != nil {
		t.Fatal(err)
	}
	arrived(t, a, c, "drain")
}

// gRPC keeps only the text of a failed handshake: it is read the same way, and the batch is kept
func TestAnUntrustedCertificateOverGRPC(t *testing.T) {
	server := httptest.NewUnstartedServer(http.NotFoundHandler())
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	s, err := newSink(context.Background(), &Config{Endpoint: server.URL, Protocol: ProtocolGRPC}, nil, nil, nil,
		func(string, error) {})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err = s.export(ctx, []queued{{event: Event{Kind: "drain"}, seq: 1, at: time.Now()}})
	if err == nil || refused(err) || !strings.HasPrefix(Sanitize(err), "the destination's certificate is not signed") {
		t.Errorf("%v: refused %v, %q", err, err != nil && refused(err), Sanitize(err))
	}
	done, stop := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer stop()
	s.shutdown(done)
}

// a collector that restarts refuses connections for a while: the records are sent again, in order
func TestRecordsOutliveACollectorsRestart(t *testing.T) {
	c := newCollector(t)
	addr := c.server.Listener.Addr().String()
	a := New(logr.Discard(), nil)
	run(t, a)
	if err := a.Configure(context.Background(), c.config()); err != nil {
		t.Fatal(err)
	}
	c.server.Close()
	a.Emit(context.Background(), Event{Kind: "one"})
	eventually(t, "the state says so", func() bool { return a.State().LastError == "the destination is unreachable" })
	a.Emit(context.Background(), Event{Kind: "two"})
	again := newCollector(t)
	front, err := net.Listen("tcp", addr)
	if err != nil {
		t.Skipf("the port %s was taken meanwhile: %v", addr, err)
	}
	t.Cleanup(func() { _ = front.Close() })
	go forward(front, again.server.Listener.Addr().String())
	arrived(t, a, again, "one,two")
}

// what the destination would refuse again is dropped, and the records behind it go
func TestRefused(t *testing.T) {
	grpcErr := func(c codes.Code) error { return status.Error(c, "x") }
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{errString("failed to send logs to https://otel/v1/logs: 400 Bad Request (body: x)"), true},
		{errString("failed to send logs to https://otel/v1/logs: 500 Internal Server Error (body: x)"), true},
		{errString("failed to send logs to https://otel/v1/logs: 503 Service Unavailable (body: x)"), false},
		{errString("failed to send logs to https://otel/v1/logs: 401 Unauthorized (body: x)"), false},
		{errString("dial tcp 10.0.0.1:4318: connect: connection refused"), false},
		{context.DeadlineExceeded, false},
		{grpcErr(codes.InvalidArgument), true},
		{grpcErr(codes.ResourceExhausted), true},
		{grpcErr(codes.Unavailable), false},
		{fmt.Errorf("export: %w", grpcErr(codes.Unauthenticated)), false},
	} {
		if got := refused(tc.err); got != tc.want {
			t.Errorf("refused(%v) = %v", tc.err, got)
		}
	}
}

func TestARefusedBatchDoesNotHoldTheNext(t *testing.T) {
	c := newCollector(t)
	a := New(logr.Discard(), nil)
	run(t, a)
	if err := a.Configure(context.Background(), c.config()); err != nil {
		t.Fatal(err)
	}
	c.set(400, "no")
	a.Emit(context.Background(), Event{Kind: "refused"})
	eventually(t, "it is dropped", func() bool { return a.Dropped(DropExportFailed) == 1 })
	c.set(0, "")
	a.Emit(context.Background(), Event{Kind: "next"})
	eventually(t, "the next arrives", func() bool { return kinds(c) == "next" })
}
