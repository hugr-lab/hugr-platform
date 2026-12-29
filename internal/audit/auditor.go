package audit

import (
	"context"
	"errors"
	"fmt"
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
	// a batch the destination did not take is sent again after retryFirst, then twice as long each time, to retryMost
	retryFirst = time.Second
	retryMost  = 10 * time.Second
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
	none    bool    // it is known that there is no destination: records are dropped. Until then they wait in the queue

	countMu sync.Mutex
	records map[[2]string]int64 // kind, outcome
	dropped map[string]*atomic.Int64

	// wrong is what fails now, by what: the setup, or a signal's export; empty: healthy
	wrongMu sync.Mutex
	wrong   map[string]string

	gaugeMu   sync.Mutex
	gauges    []Gauge
	producers []sdkmetric.Producer

	// prefix of the auditor's own metrics, and whose records they count in their descriptions
	prefix, whose string
	// refusedAt asks the worker to read the credential again (a metric or span export was refused)
	refusedAt chan struct{}
	// buildMu: one exporter is made at a time, or one of two would be left running; renewed is when the credential was
	// last read again, under it
	buildMu sync.Mutex
	renewed time.Time

	tapMu sync.Mutex
	taps  []func(Event, uint64)
}

// Credentials reads the headers the destination's tresor secret gives (spec 022: an http secret).
type Credentials func(ctx context.Context, secret string) (map[string]string, error)

// New is an auditor not told its destination yet: its records wait in the queue until Configure names one, or says
// there is none - then they are counted as dropped, cause "no exporter".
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

func newAuditor(log logr.Logger, cred Credentials, size int) *Auditor {
	a := &Auditor{log: log, now: time.Now, cred: cred, queue: make(chan queued, size),
		records: map[[2]string]int64{}, dropped: map[string]*atomic.Int64{}, prefix: "hugr.audit",
		whose: "the orchestrator's audit", refusedAt: make(chan struct{}, 1)}
	for _, c := range dropCauses {
		a.dropped[c] = &atomic.Int64{}
	}
	a.wrong = map[string]string{}
	return a
}

// Emit numbers the event and queues it. It never waits: a full queue drops it, and so does the lack of a destination
// (one not known yet, or not set up yet, only makes it wait); each counted by its cause.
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
	inert := a.none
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
	s := State{Healthy: true}
	a.wrongMu.Lock()
	for _, what := range []string{setup, records, metricsSignal, spansSignal} {
		if e, ok := a.wrong[what]; ok {
			s.Healthy, s.LastError = false, e
			break
		}
	}
	a.wrongMu.Unlock()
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
		{Name: a.prefix + ".healthy", Description: "1 while the last export of every signal succeeded",
			Read: func(context.Context) []Point {
				if a.State().Healthy {
					return []Point{{Value: 1}}
				}
				return []Point{{Value: 0}}
			}},
	}
	a.gaugeMu.Lock()
	defer a.gaugeMu.Unlock()
	return append(own, a.gauges...)
}

// NotReady says that a destination is named and cannot be set up yet, and why (one of our own fixed sentences). The
// records wait for it; a destination set up already stays.
func (a *Auditor) NotReady(err error) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.none = false
	without := a.sink == nil
	a.mu.Unlock()
	if without {
		a.failing(setup, err)
	}
}

// Configure sets the destination (nil: none). The same destination set up already changes nothing; another one, or
// one whose setup failed before, replaces the exporter: its credential is read from tresor again. An error is the
// setup's, already in the state's lastError; the records wait in the queue until a setup succeeds.
func (a *Auditor) Configure(ctx context.Context, cfg *Config) error {
	if a == nil {
		return nil
	}
	key := ""
	if cfg != nil {
		key = cfg.key()
	}
	same := func() bool {
		a.mu.RLock()
		defer a.mu.RUnlock()
		return key == a.applied && !a.failed && (cfg != nil || a.none)
	}
	if same() {
		return nil
	}
	a.buildMu.Lock()
	defer a.buildMu.Unlock()
	if same() {
		return nil // made while this one waited
	}
	a.mu.Lock()
	old := a.sink
	a.sink, a.config, a.applied, a.failed, a.none = nil, cfg, key, false, cfg == nil
	a.mu.Unlock()
	if old != nil {
		a.shutdown(old)
	}
	if cfg == nil {
		a.allWell()
		return nil
	}
	return a.build(ctx, cfg, key)
}

// build under buildMu.
func (a *Auditor) build(ctx context.Context, cfg *Config, key string) error {
	a.gaugeMu.Lock()
	producers := append([]sdkmetric.Producer(nil), a.producers...)
	a.gaugeMu.Unlock()
	s, err := newSink(ctx, cfg, a.cred, a.metrics(), producers, a.exported)
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		a.failed = true
		a.failing(setup, err)
		return err
	}
	a.sink, a.failed = s, false
	a.allWell()
	return nil
}

// reauthenticate builds the exporter again with the credential read anew (after a 401), once in renewEvery whatever was
// refused: a destination that refuses every credential does not make tresor be asked at each export. The old exporter's
// last export is refused too, and is no news.
func (a *Auditor) reauthenticate(ctx context.Context) {
	a.buildMu.Lock()
	defer a.buildMu.Unlock()
	if time.Since(a.renewed) < renewEvery {
		return
	}
	a.renewed = time.Now()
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
	select {
	case <-a.refusedAt:
	default:
	}
}

func (a *Auditor) shutdown(s *sink) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.shutdown(ctx)
}

// What can fail.
const (
	setup         = "setup"
	records       = "records"
	metricsSignal = "metrics"
	spansSignal   = "spans"
)

// exported is a metric or span export's end (nil: it went): the log records' own export sees its own, but a process
// with few records would go on with an old credential, and a destination that takes no metrics would go unseen.
func (a *Auditor) exported(what string, err error) {
	if err == nil {
		a.well(what)
		return
	}
	if unauthorized(err) {
		err = fmt.Errorf("%w: %w", errUnauthorized, err)
		select {
		case a.refusedAt <- struct{}{}:
		default:
		}
	}
	a.failing(what, err)
}

func (a *Auditor) well(what string) {
	a.wrongMu.Lock()
	delete(a.wrong, what)
	a.wrongMu.Unlock()
}

func (a *Auditor) allWell() {
	a.wrongMu.Lock()
	clear(a.wrong)
	a.wrongMu.Unlock()
}

// failing keeps what fails, and logs it when it is new.
func (a *Auditor) failing(what string, err error) {
	msg := Sanitize(err)
	a.wrongMu.Lock()
	known := a.wrong[what] == msg
	a.wrong[what] = msg
	a.wrongMu.Unlock()
	if !known {
		a.log.Info("telemetry fails", "what", what, "reason", msg)
	}
}

// NeedLeaderElection: every replica sends its own records.
func (a *Auditor) NeedLeaderElection() bool { return false }

// Start sends the queued records in batches until ctx ends, then the rest within a few seconds. A batch the destination
// could not take is kept and sent again; meanwhile the records behind it wait in the queue.
func (a *Auditor) Start(ctx context.Context) error {
	ticker := time.NewTicker(batchPeriod)
	defer ticker.Stop()
	var batch []queued
	var wait time.Duration // since the last failure; 0: the last batch went
	var next time.Time
	flush := func() {
		if len(batch) == 0 || time.Now().Before(next) {
			return
		}
		if a.export(ctx, batch) {
			batch, wait, next = batch[:0], 0, time.Time{}
			return
		}
		wait = min(max(2*wait, retryFirst), retryMost)
		next = time.Now().Add(wait)
	}
	for {
		queue := a.queue
		if len(batch) >= batchSize {
			queue = nil // the batch waits for its next try
		}
		select {
		case <-ctx.Done():
			a.finish(batch)
			return nil
		case q := <-queue:
			batch = append(batch, q)
			if len(batch) >= batchSize {
				flush()
			}
		case <-ticker.C:
			flush()
		case <-a.refusedAt:
			flush()
			a.reauthenticate(ctx)
		}
	}
}

// finish sends what is left, once, within a few seconds; what the destination does not take is lost, and counted.
func (a *Auditor) finish(batch []queued) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for drained := false; !drained; {
		select {
		case q := <-a.queue:
			batch = append(batch, q)
		default:
			drained = true
		}
	}
	if len(batch) > 0 && !a.export(ctx, batch) {
		a.lost(batch, "the process ends")
	}
	a.mu.Lock()
	s := a.sink
	a.sink = nil
	a.mu.Unlock()
	if s != nil {
		s.shutdown(ctx)
	}
}

// export sends the batch, and says whether it is done with: sent, or dropped. A batch the destination could not take
// now is not - it is to be sent again. One tried twice may arrive twice, with the same numbers.
func (a *Auditor) export(ctx context.Context, batch []queued) bool {
	a.mu.RLock()
	s, none := a.sink, a.none
	a.mu.RUnlock()
	if s == nil {
		if none {
			a.dropped[DropNoExporter].Add(int64(len(batch)))
		}
		return none
	}
	err := s.export(ctx, batch)
	if err == nil {
		a.well(records)
		return true
	}
	if errors.Is(err, errReplaced) {
		return false
	}
	a.failing(records, err)
	if errors.Is(err, errUnauthorized) {
		a.reauthenticate(ctx)
		return false
	}
	if refused(err) {
		a.lost(batch, Sanitize(err))
		return true
	}
	return false
}

func (a *Auditor) lost(batch []queued, reason string) {
	a.dropped[DropExportFailed].Add(int64(len(batch)))
	a.log.Info("audit records not exported", "records", len(batch), "reason", reason)
}
