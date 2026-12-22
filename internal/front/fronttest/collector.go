// Package fronttest is a telemetry destination for the front's tests: OTLP over HTTPS, kept in memory.
package fronttest

import (
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	collogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	colmetrics "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	coltrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"
)

// Collector keeps what it was sent.
type Collector struct {
	Server *httptest.Server
	// Bearer, when set, is the only token taken; anything else is a 401
	mu      sync.Mutex
	bearer  string
	refused int
	logs    []*logspb.LogRecord
	spans   []*tracepb.Span
	metrics map[string]*metricspb.Metric
	text    strings.Builder
}

// NewCollector starts one for the test.
func NewCollector(t *testing.T) *Collector {
	t.Helper()
	c := &Collector{metrics: map[string]*metricspb.Metric{}}
	c.Server = httptest.NewTLSServer(http.HandlerFunc(c.serve))
	t.Cleanup(c.Server.Close)
	return c
}

func (c *Collector) serve(w http.ResponseWriter, r *http.Request) {
	data, _ := io.ReadAll(r.Body)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.bearer != "" && r.Header.Get("Authorization") != "Bearer "+c.bearer {
		c.refused++
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var got proto.Message
	switch r.URL.Path {
	case "/v1/logs":
		m := &collogs.ExportLogsServiceRequest{}
		_ = proto.Unmarshal(data, m)
		for _, rl := range m.ResourceLogs {
			for _, sl := range rl.ScopeLogs {
				c.logs = append(c.logs, sl.LogRecords...)
			}
		}
		got = m
	case "/v1/metrics":
		m := &colmetrics.ExportMetricsServiceRequest{}
		_ = proto.Unmarshal(data, m)
		for _, rm := range m.ResourceMetrics {
			for _, sm := range rm.ScopeMetrics {
				for _, one := range sm.Metrics {
					c.metrics[one.Name] = one
				}
			}
		}
		got = m
	case "/v1/traces":
		m := &coltrace.ExportTraceServiceRequest{}
		_ = proto.Unmarshal(data, m)
		for _, rs := range m.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				c.spans = append(c.spans, ss.Spans...)
			}
		}
		got = m
	default:
		w.WriteHeader(http.StatusNotFound)
		return
	}
	c.text.WriteString(prototext.Format(got))
	w.Header().Set("Content-Type", "application/x-protobuf")
}

// Accept only this bearer token from now on.
func (c *Collector) Accept(token string) {
	c.mu.Lock()
	c.bearer = token
	c.mu.Unlock()
}

// Refused is how many exports were refused.
func (c *Collector) Refused() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.refused
}

// CAFile holds the collector's certificate.
func (c *Collector) CAFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ca.crt")
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Server.Certificate().Raw})
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// Logs whose body begins with prefix.
func (c *Collector) Logs(prefix string) []*logspb.LogRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []*logspb.LogRecord
	for _, l := range c.logs {
		if strings.HasPrefix(l.Body.GetStringValue(), prefix) {
			out = append(out, l)
		}
	}
	return out
}

// Spans received.
func (c *Collector) Spans() []*tracepb.Span {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*tracepb.Span(nil), c.spans...)
}

// Metric by name as last received, nil when it was not.
func (c *Collector) Metric(name string) *metricspb.Metric {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.metrics[name]
}

// Text is everything received, every signal, as text: what a test looks for a secret in.
func (c *Collector) Text() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.text.String()
}

// Eventually waits for ok.
func Eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("not within 15s: %s", what)
		}
	}
}
