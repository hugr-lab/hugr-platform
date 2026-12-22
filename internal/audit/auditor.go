package audit

import (
	"context"
	"errors"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// The causes a record is dropped for.
const (
	DropQueueFull    = "queue full"
	DropNoExporter   = "no exporter"
	DropExportFailed = "export failed"
)

var dropCauses = []string{DropQueueFull, DropNoExporter, DropExportFailed}

const (
	queueSize   = 4096
	batchSize   = 256
	batchPeriod = time.Second
	renewEvery  = 10 * time.Second
)

type queued struct {
	event Event
	seq   uint64
	at    time.Time
	span  trace.SpanContext
}

// Auditor numbers the events of this process and sends them to the destination it is configured with. Every replica
// has one: a console, webhook or node API event comes from the replica that served it, a controller's from the leader,
// the only one that reconciles. A nil Auditor records nothing.
type Auditor struct {
	log  logr.Logger
	now  func() time.Time
	cred Credentials

	queue chan queued
	seq   atomic.Uint64

	mu      sync.RWMutex
	sink    *sink
	config  *Config // the destination asked for (nil: none)
	applied string  // the key of the config the sink was built from ("" with none)
	failed  bool    // the destination asked for could not be set up: tried again at the next Configure

	countMu sync.Mutex
	records map[[2]string]int64 // kind, outcome
	dropped map[string]*atomic.Int64

	healthy   atomic.Bool
	lastError atomic.Pointer[string]

	gaugeMu   sync.Mutex
	gauges    []Gauge
	producers []sdkmetric.Producer

	// prefix of the auditor's own metrics, and whose records they count in their descriptions
	prefix, whose string
	// refusedAt asks the worker to read the credential again (a metric or span export was refused)
	refusedAt chan struct{}

	tapMu sync.Mutex
	taps  []func(Event, uint64)
}

// Credentials reads the headers the destination's tresor secret gives (spec 022: an http secret).
type Credentials func(ctx context.Context, secret string) (map[string]string, error)

// New is an auditor with no destination: its records are counted as dropped, cause "no exporter".
func New(log logr.Logger, cred Credentials) *Auditor {
	return newAuditor(log, cred, queueSize)
}

// NewFor is an auditor of another process (the front, spec 035): its own metrics are named by prefix.
func NewFor(log logr.Logger, cred Credentials, prefix, whose string) *Auditor {
	a := newAuditor(log, cred, queueSize)
	a.prefix, a.whose = prefix, whose
	return a
}

// Produce adds metrics kept elsewhere (a Prometheus registry), exported from the next destination set up on. Before
// the first Configure.
func (a *Auditor) Produce(p sdkmetric.Producer) {
	a.gaugeMu.Lock()
	a.producers = append(a.producers, p)
	a.gaugeMu.Unlock()
}

// Tracer of the destination now: one that records nothing with none, or with one that takes no traces.
func (a *Auditor) Tracer() trace.Tracer {
	if a != nil {
		a.mu.RLock()
		defer a.mu.RUnlock()
		if a.sink != nil && a.sink.traces != nil {
			return a.sink.traces.Tracer("github.com/hugr-lab/hugr-platform/audit")
		}
	}
	return noop.NewTracerProvider().Tracer("")
}

// refused asks for the credential to be read again, once however many exports were refused.
func (a *Auditor) refused() {
	select {
	case a.refusedAt <- struct{}{}:
	default:
	}
}

func newAuditor(log logr.Logger, cred Credentials, size int) *Auditor {
	a := &Auditor{log: log, now: time.Now, cred: cred, queue: make(chan queued, size),
		records: map[[2]string]int64{}, dropped: map[string]*atomic.Int64{}, prefix: "hugr.audit",
		whose: "the orchestrator's audit", refusedAt: make(chan struct{}, 1)}
	for _, c := range dropCauses {
		a.dropped[c] = &atomic.Int64{}
	}
	a.healthy.Store(true)
	return a
}

// Emit numbers the event and queues it. It never waits: a full queue drops it, and no destination drops it; each
// counted by its cause.
func (a *Auditor) Emit(ctx context.Context, e Event) {
	if a == nil {
		return
	}
	if e.Outcome == "" {
		e.Outcome = Done
	}
	a.countMu.Lock()
	a.records[[2]string{e.Kind, string(e.Outcome)}]++
	a.countMu.Unlock()
	q := queued{event: e, seq: a.seq.Add(1), at: a.now(), span: trace.SpanContextFromContext(ctx)}
	a.tapMu.Lock()
	for _, tap := range a.taps {
		tap(e, q.seq)
	}
	a.tapMu.Unlock()
	a.mu.RLock()
	inert := a.sink == nil
	a.mu.RUnlock()
	if inert {
		a.dropped[DropNoExporter].Add(1)
		return
	}
	select {
	case a.queue <- q:
	default:
		a.dropped[DropQueueFull].Add(1)
	}
}

// Tap calls fn with every event as it is emitted, before it is queued: what a test reads the records by.
func (a *Auditor) Tap(fn func(e Event, seq uint64)) {
	a.tapMu.Lock()
	a.taps = append(a.taps, fn)
	a.tapMu.Unlock()
}

// State is the export's state, for status.telemetry.
type State struct {
	Healthy   bool
	LastError string
	Dropped   int64
}

// State of the export now.
func (a *Auditor) State() State {
	if a == nil {
		return State{Healthy: true}
	}
	s := State{Healthy: a.healthy.Load()}
	if e := a.lastError.Load(); e != nil {
		s.LastError = *e
	}
	for _, c := range dropCauses {
		s.Dropped += a.dropped[c].Load()
	}
	return s
}

// Dropped is how many records were dropped for a cause.
func (a *Auditor) Dropped(cause string) int64 {
	if a == nil {
		return 0
	}
	if d, ok := a.dropped[cause]; ok {
		return d.Load()
	}
	return 0
}

// Records is how many events of a kind ended so (emitted, whatever became of them).
func (a *Auditor) Records(kind string, outcome Outcome) int64 {
	if a == nil {
		return 0
	}
	a.countMu.Lock()
	defer a.countMu.Unlock()
	return a.records[[2]string{kind, string(outcome)}]
}

func (a *Auditor) recordCounts() map[[2]string]int64 {
	a.countMu.Lock()
	defer a.countMu.Unlock()
	out := make(map[[2]string]int64, len(a.records))
	for k, v := range a.records {
		out[k] = v
	}
	return out
}

// Point is one value of a gauge or counter, with its attributes.
type Point struct {
	Value int64
	Attrs map[string]string
}

// Gauge is a metric read when the metrics are exported: a counter (cumulative) or a gauge.
type Gauge struct {
	Name        string
	Description string
	Unit        string
	Counter     bool
	Read        func(context.Context) []Point
}

// Observe adds a metric, exported with the audit's own from the next destination set up on.
func (a *Auditor) Observe(g Gauge) {
	if a == nil {
		return
	}
	a.gaugeMu.Lock()
	a.gauges = append(a.gauges, g)
	a.gaugeMu.Unlock()
	a.mu.Lock()
	if a.config != nil {
		a.applied = "" // rebuilt at the next Configure, with this metric
	}
	a.mu.Unlock()
}

func (a *Auditor) metrics() []Gauge {
	own := []Gauge{
		{Name: a.prefix + ".records", Description: a.whose + " records, by kind and outcome", Counter: true,
			Read: func(context.Context) []Point {
				counts := a.recordCounts()
				points := make([]Point, 0, len(counts))
				for k, v := range counts {
					points = append(points, Point{Value: v, Attrs: map[string]string{"hugr.kind": k[0], "hugr.outcome": k[1]}})
				}
				sort.Slice(points, func(i, j int) bool {
					return points[i].Attrs["hugr.kind"]+points[i].Attrs["hugr.outcome"] <
						points[j].Attrs["hugr.kind"]+points[j].Attrs["hugr.outcome"]
				})
				return points
			}},
		{Name: a.prefix + ".dropped", Description: a.whose + " records dropped, by cause", Counter: true,
			Read: func(context.Context) []Point {
				points := make([]Point, 0, len(dropCauses))
				for _, c := range dropCauses {
					points = append(points, Point{Value: a.dropped[c].Load(), Attrs: map[string]string{"cause": c}})
				}
				return points
			}},
		{Name: a.prefix + ".healthy", Description: "1 while the last export succeeded",
			Read: func(context.Context) []Point {
				if a.healthy.Load() {
					return []Point{{Value: 1}}
				}
				return []Point{{Value: 0}}
			}},
	}
	a.gaugeMu.Lock()
	defer a.gaugeMu.Unlock()
	return append(own, a.gauges...)
}

// Configure sets the destination (nil: none). The same destination set up already changes nothing; another one, or
// one whose setup failed before, replaces the exporter: its credential is read from tresor again. An error is the
// setup's, already in the state's lastError; the records go on being counted as dropped until a setup succeeds.
func (a *Auditor) Configure(ctx context.Context, cfg *Config) error {
	if a == nil {
		return nil
	}
	key := ""
	if cfg != nil {
		key = cfg.key()
	}
	a.mu.Lock()
	if key == a.applied && !a.failed {
		a.mu.Unlock()
		return nil
	}
	old := a.sink
	a.sink, a.config, a.applied, a.failed = nil, cfg, key, false
	a.mu.Unlock()
	if old != nil {
		a.shutdown(old)
	}
	if cfg == nil {
		a.setHealthy()
		return nil
	}
	return a.build(ctx, cfg, key)
}

func (a *Auditor) build(ctx context.Context, cfg *Config, key string) error {
	a.gaugeMu.Lock()
	producers := append([]sdkmetric.Producer(nil), a.producers...)
	a.gaugeMu.Unlock()
	s, err := newSink(ctx, cfg, a.cred, a.metrics(), producers, a.refused)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.applied != key {
		// replaced while it was built: the newer one stands
		if s != nil {
			go a.shutdown(s)
		}
		return nil
	}
	if err != nil {
		a.failed = true
		a.setError(err)
		a.log.Info("the audit's destination is not set up", "reason", Sanitize(err))
		return err
	}
	a.sink = s
	return nil
}

// reauthenticate builds the exporter again with the credential read anew (after a 401).
func (a *Auditor) reauthenticate(ctx context.Context) {
	a.mu.Lock()
	cfg, key, old := a.config, a.applied, a.sink
	a.sink = nil
	a.mu.Unlock()
	if cfg == nil {
		return
	}
	if old != nil {
		a.shutdown(old)
	}
	_ = a.build(ctx, cfg, key)
}

func (a *Auditor) shutdown(s *sink) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.shutdown(ctx)
}

func (a *Auditor) setHealthy() {
	a.healthy.Store(true)
	a.lastError.Store(nil)
}

func (a *Auditor) setError(err error) {
	a.healthy.Store(false)
	msg := Sanitize(err)
	a.lastError.Store(&msg)
}

// NeedLeaderElection: every replica sends its own records.
func (a *Auditor) NeedLeaderElection() bool { return false }

// Start sends the queued records in batches until ctx ends, then the rest within a few seconds.
func (a *Auditor) Start(ctx context.Context) error {
	ticker := time.NewTicker(batchPeriod)
	defer ticker.Stop()
	var batch []queued
	var renewed time.Time
	flush := func(ctx context.Context) {
		if len(batch) > 0 {
			a.export(ctx, batch)
			batch = batch[:0]
		}
	}
	for {
		select {
		case <-ctx.Done():
			final, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			for drained := false; !drained; {
				select {
				case q := <-a.queue:
					batch = append(batch, q)
				default:
					drained = true
				}
			}
			flush(final)
			a.mu.Lock()
			s := a.sink
			a.sink = nil
			a.mu.Unlock()
			if s != nil {
				s.shutdown(final)
			}
			cancel()
			return nil
		case q := <-a.queue:
			batch = append(batch, q)
			if len(batch) >= batchSize {
				flush(ctx)
			}
		case <-ticker.C:
			flush(ctx)
		case <-a.refusedAt:
			flush(ctx)
			if time.Since(renewed) >= renewEvery { // a destination that refuses every credential is not asked at each export
				renewed = time.Now()
				a.setError(errUnauthorized)
				a.reauthenticate(ctx)
			}
		}
	}
}

func (a *Auditor) export(ctx context.Context, batch []queued) {
	a.mu.RLock()
	s := a.sink
	a.mu.RUnlock()
	if s == nil {
		a.dropped[DropNoExporter].Add(int64(len(batch)))
		return
	}
	err := s.export(ctx, batch)
	if err == nil {
		a.setHealthy()
		return
	}
	a.dropped[DropExportFailed].Add(int64(len(batch)))
	if errors.Is(err, errReplaced) {
		return
	}
	a.setError(err)
	a.log.Info("audit records not exported", "records", len(batch), "reason", Sanitize(err))
	if errors.Is(err, errUnauthorized) {
		a.reauthenticate(ctx)
	}
}
