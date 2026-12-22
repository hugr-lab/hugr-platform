package report

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/hugr-lab/hugr-platform/internal/audit"
	"github.com/hugr-lab/hugr-platform/internal/front/fronttest"
	"github.com/hugr-lab/hugr-platform/internal/front/metrics"
)

func quiet() *slog.Logger { return slog.New(slog.DiscardHandler) }

// TestDestination: the credential is the front's own from tresor, a rotated one is read again without a record to send,
// and the front's records and metrics arrive with no credential in them.
func TestDestination(t *testing.T) {
	c := fronttest.NewCollector(t)
	const first, second = "bearer-first-0a1b", "bearer-second-2c3d"
	c.Accept(first)
	var now atomic.Value
	now.Store(first)
	mux := http.NewServeMux()
	vault := httptest.NewUnstartedServer(mux)
	vault.TLS = c.Server.TLS.Clone() // one CA for both, as the platform's bundle is
	vault.StartTLS()
	defer vault.Close()
	mux.HandleFunc("/.well-known/duckdb-secrets", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"protocol": "duckdb-secrets/1", "api": vault.URL})
	})
	mux.HandleFunc("/v1/secrets/otel", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer the-fronts-own" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"name": "otel", "type": "http",
			"params": map[string]string{"bearer_token": now.Load().(string)}})
	})
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("the-fronts-own"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := &Destination{Endpoint: c.Server.URL, Auth: "otel", Tresor: strings.TrimPrefix(vault.URL, "https://"),
		TokenFile: token, CAFile: c.CAFile(t), Resource: map[string]string{"hugr.platform": "hugr"}}
	var log bytes.Buffer
	ctx, stop := context.WithCancel(context.Background())
	a, done := d.Start(ctx, "front-1", Bridge{Gatherer: metrics.Registry(), Started: time.Now()},
		slog.New(slog.NewJSONHandler(&log, nil)))
	fronttest.Eventually(t, "the front's start", func() bool { return len(c.Logs("front.start")) == 1 })

	c.Accept(second)
	now.Store(second)
	r := &Reporter{Log: quiet(), Audit: a}
	r.Begin(context.Background(), Quack, Fetch, "fetch").End(AnswerCut, nil) // refused, and the credential read again
	fronttest.Eventually(t, "a refusal", func() bool { return c.Refused() > 0 })
	fronttest.Eventually(t, "a record by the new credential", func() bool {
		r.Begin(context.Background(), Quack, Statement, "prepare").End(NoNode, nil)
		time.Sleep(200 * time.Millisecond)
		return len(c.Logs("front.call refused")) > 0
	})
	stop()
	<-done // the last export: the metrics are sent as the exporter stops
	if m := c.Metric("hugr.front.call.duration"); m == nil || m.GetHistogram() == nil {
		t.Errorf("no histogram of the calls' time: %v", m)
	}
	if m := c.Metric("hugr.front.calls"); m == nil || !m.GetSum().GetIsMonotonic() {
		t.Errorf("no counter of the calls: %v", m)
	}
	if c.Metric("hugr.front.telemetry.healthy") == nil || c.Metric("hugr.audit.healthy") != nil {
		t.Error("the export's own metrics are not under the front's name")
	}
	for _, text := range []string{c.Text(), log.String()} {
		for _, secret := range []string{first, second, "the-fronts-own"} {
			if strings.Contains(text, secret) {
				t.Errorf("a credential is in what the front says")
			}
		}
	}
	if !strings.Contains(c.Text(), ServiceName) || !strings.Contains(c.Text(), "front-1") {
		t.Error("the resource does not name the front and its pod")
	}
}

// TestNoToken: an operator that knows no audience gives no token; the front runs and says why nothing is sent.
func TestNoToken(t *testing.T) {
	_, err := (&Destination{Endpoint: "https://x", Auth: "otel"}).credential(context.Background(), "otel")
	if err == nil || !strings.Contains(err.Error(), "audience") {
		t.Errorf("no token: %v", err)
	}
}

// TestFullQueue: with nobody taking the records, a call's end does not wait.
func TestFullQueue(t *testing.T) {
	c := fronttest.NewCollector(t)
	d := &Destination{Endpoint: c.Server.URL, CAFile: c.CAFile(t)}
	cfg, err := d.config("front-1")
	if err != nil {
		t.Fatal(err)
	}
	a := audit.NewFor(logr.Discard(), nil, "x", "x")
	if err := a.Configure(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	r := &Reporter{Log: quiet(), Audit: a} // the auditor is not started: its queue only fills
	started := time.Now()
	for i := 0; i < 20000; i++ {
		r.Begin(context.Background(), Quack, Fetch, "fetch").End(AnswerCut, nil)
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Errorf("20000 calls ended in %s", took)
	}
	if a.Dropped(audit.DropQueueFull) == 0 {
		t.Error("the queue never filled: nothing was checked")
	}
}

// TestHistogram: Prometheus's buckets hold those below them, OTLP's do not.
func TestHistogram(t *testing.T) {
	h := prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "hugr_front_call_duration_seconds",
		Buckets: []float64{1, 10}}, []string{"kind"})
	registry := prometheus.NewRegistry()
	registry.MustRegister(h)
	for _, v := range []float64{0.5, 0.6, 5, 100} {
		h.WithLabelValues("fetch").Observe(v)
	}
	got, err := Bridge{Gatherer: registry}.Produce(context.Background())
	if err != nil || len(got) != 1 || len(got[0].Metrics) != 1 {
		t.Fatalf("%v %v", got, err)
	}
	p := got[0].Metrics[0].Data.(metricdata.Histogram[float64]).DataPoints[0]
	if len(p.BucketCounts) != 3 || p.BucketCounts[0] != 2 || p.BucketCounts[1] != 1 || p.BucketCounts[2] != 1 ||
		p.Count != 4 || p.Sum != 106.1 {
		t.Errorf("%+v", p)
	}
}

// TestServerLog: Go's server names clients and quotes them; the front's log does not.
func TestServerLog(t *testing.T) {
	var out bytes.Buffer
	l := ServerLog(slog.New(slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug})))
	l.Printf("http: TLS handshake error from 10.1.2.3:555: EOF")
	l.Printf("http: panic serving 10.1.2.3:555: secret")
	l.Printf("http: something of 10.1.2.3")
	if s := out.String(); strings.Contains(s, "10.1.2.3") || strings.Contains(s, "secret") || strings.Count(s, "\n") != 3 {
		t.Errorf("%s", s)
	}
}
