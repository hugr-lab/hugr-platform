package audit

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
)

// taken counts the exports to a path the collector took with a header, and refuses any other.
func (c *fakeCollector) onlyTakes(accepted *atomic.Value) *sync.Map {
	var seen sync.Map
	c.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != accepted.Load().(string) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		n, _ := seen.LoadOrStore(r.URL.Path, new(atomic.Int64))
		n.(*atomic.Int64).Add(1)
		w.Header().Set("Content-Type", "application/x-protobuf")
	})
	return &seen
}

func taken(seen *sync.Map, path string) int64 {
	if n, ok := seen.Load(path); ok {
		return n.(*atomic.Int64).Load()
	}
	return 0
}

// TestRotationSeenByMetricsAlone: a process with no record to send reads a rotated credential again, once, and is healthy
// after it.
func TestRotationSeenByMetricsAlone(t *testing.T) {
	c := newCollector(t)
	var accepted, current atomic.Value
	accepted.Store("one")
	current.Store("one")
	seen := c.onlyTakes(&accepted)
	var reads atomic.Int64
	a := newAuditor(logr.Discard(), func(context.Context, string) (map[string]string, error) {
		reads.Add(1)
		return map[string]string{"Authorization": current.Load().(string)}, nil
	}, 10)
	run(t, a)
	cfg := c.config()
	cfg.Auth, cfg.MetricInterval = "otel", 50*time.Millisecond
	if err := a.Configure(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	eventually(t, "metrics by the first credential", func() bool { return taken(seen, "/otlp/v1/metrics") > 0 })
	current.Store("two")
	accepted.Store("two")
	eventually(t, "the credential read again", func() bool { return reads.Load() == 2 })
	before := taken(seen, "/otlp/v1/metrics")
	eventually(t, "metrics by the second", func() bool { return taken(seen, "/otlp/v1/metrics") > before })
	eventually(t, "healthy again", func() bool { return a.State().Healthy })
	if n := reads.Load(); n != 2 {
		t.Errorf("the credential was read %d times for one rotation", n)
	}
}

// TestOneRotationOneRead: a record's refusal reads the credential again; the old exporter's last metrics, refused too, do
// not make it be read once more or leave the state unhealthy. A destination that goes on refusing is not asked for each.
func TestOneRotationOneRead(t *testing.T) {
	c := newCollector(t)
	var accepted, current atomic.Value
	accepted.Store("one")
	current.Store("one")
	c.onlyTakes(&accepted)
	var reads atomic.Int64
	a := newAuditor(logr.Discard(), func(context.Context, string) (map[string]string, error) {
		reads.Add(1)
		return map[string]string{"Authorization": current.Load().(string)}, nil
	}, 100)
	run(t, a)
	cfg := c.config()
	cfg.Auth = "otel"
	if err := a.Configure(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	accepted.Store("two")
	current.Store("two")
	a.Emit(context.Background(), Event{Kind: "drain"})
	eventually(t, "the credential read again", func() bool { return reads.Load() == 2 })
	time.Sleep(300 * time.Millisecond)
	if !a.State().Healthy || reads.Load() != 2 {
		t.Errorf("after one rotation: %+v, %d reads", a.State(), reads.Load())
	}
	accepted.Store("nobody's")
	for i := 0; i < 4; i++ {
		a.Emit(context.Background(), Event{Kind: "drain"})
		time.Sleep(batchPeriod)
	}
	if reads.Load() != 2 {
		t.Errorf("a destination that refuses every credential made it be read %d times", reads.Load())
	}
}

// TestOneExporterIsLeft: setups at once - the owner's loop and the worker's re-read - leave one exporter, and none after
// the destination is taken away.
func TestOneExporterIsLeft(t *testing.T) {
	c := newCollector(t)
	var accepted atomic.Value
	accepted.Store("one")
	seen := c.onlyTakes(&accepted)
	var reads atomic.Int64
	a := newAuditor(logr.Discard(), func(context.Context, string) (map[string]string, error) {
		if reads.Add(1) == 1 {
			return nil, errors.New("not yet")
		}
		time.Sleep(50 * time.Millisecond)
		return map[string]string{"Authorization": "one"}, nil
	}, 10)
	cfg := c.config()
	cfg.Auth, cfg.MetricInterval = "otel", 20*time.Millisecond
	if a.Configure(context.Background(), cfg) == nil {
		t.Fatal("the first setup did not fail")
	}
	var both sync.WaitGroup
	both.Add(2)
	go func() { defer both.Done(); _ = a.Configure(context.Background(), cfg) }()
	go func() { defer both.Done(); a.reauthenticate(context.Background()) }()
	both.Wait()
	_ = a.Configure(context.Background(), nil)
	before := taken(seen, "/otlp/v1/metrics")
	time.Sleep(300 * time.Millisecond)
	if after := taken(seen, "/otlp/v1/metrics"); after != before {
		t.Errorf("%d exports after the destination was taken away", after-before)
	}
}
