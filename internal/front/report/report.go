// Package report is what the front says of the calls through it (spec 035): each call's outcome and time in its
// metrics, a record for a call that went wrong, and a span for a Flight call whose client sampled its trace. Nothing
// here holds a token, a cookie, a connection id, statement text or a client's address, and a call never waits for it.
package report

import (
	"bytes"
	"context"
	"log"
	"log/slog"
	"regexp"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	otelcodes "go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/hugr-lab/hugr-platform/internal/audit"
	"github.com/hugr-lab/hugr-platform/internal/front/fleet"
	"github.com/hugr-lab/hugr-platform/internal/front/metrics"
)

// The protocols and the kinds of a call.
const (
	Flight = "flight"
	Quack  = "quack"
	TDS    = "tds"

	Connect   = "connect"
	Statement = "statement"
	Fetch     = "fetch"
	Other     = "other"
)

// How a call ended. The first four are a call that went well: the node answered it, whatever it answered.
const (
	Routed   = "routed"
	Seated   = "seated"
	Reseated = "re-seated"
	// Moved: the call took its session from a node that is leaving to another (spec 040)
	Moved = "moved"

	UnknownLabel  = "unknown_label"
	NoNode        = "no_node"
	HolderGone    = "holder_gone"
	UpstreamError = "upstream_error"
	Refused       = "refused"
	AnswerCut     = "answer_cut"
	ClientGone    = "client_gone"
	FrontStopped  = "front_stopped"
	// NodeClosed: the node ended a client's TDS connection - it went, or it ended the session, which is its own to say
	NodeClosed = "node_closed"
)

// wrong are the outcomes with a record: how it ended there, and the fixed sentence it says.
var wrong = map[string]struct {
	outcome audit.Outcome
	reason  string
}{
	// a node that went with its clients' connections shows so: another node answers, and the client connects again
	UnknownLabel:  {audit.Refused, "the call names no node of the fleet: its client has to connect again"},
	NoNode:        {audit.Refused, "no node of the group can take a new session"},
	HolderGone:    {audit.Refused, "the node that holds the call's ticket or prepared statement is not in the fleet"},
	Refused:       {audit.Refused, "the front does not take the call"},
	UpstreamError: {audit.Failed, "the node did not answer"},
	AnswerCut:     {audit.Failed, "the node's answer broke off"},
	FrontStopped:  {audit.Failed, "the front stopped before the call ended"},
}

// Reporter is one for the process; nil reports to the metrics alone.
type Reporter struct {
	Log   *slog.Logger
	Audit *audit.Auditor // nil: no destination

	cutting atomic.Bool
	open    atomic.Int64
}

// Cut says that the front ends the calls still open itself: from now on one whose client seems to leave was cut here.
func (r *Reporter) Cut() { r.cutting.Store(true) }

// Ended waits, at most so long, until every call has said how it ended.
func (r *Reporter) Ended(wait time.Duration) {
	for deadline := time.Now().Add(wait); r.open.Load() > 0 && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
}

// Call is one call on its way.
type Call struct {
	reporter       *Reporter
	protocol, kind string
	method         string
	started        time.Time
	ctx            context.Context
	span           trace.Span
	bytes          int64
	group          string // the group it was for, when no node took it
	ended          bool
}

// Wanted are the groups the call was for, as a node of the platform named them: the record of a call no node took names
// the first.
func (c *Call) Wanted(groups []string) {
	if len(groups) > 0 && groupName.MatchString(groups[0]) {
		c.group = groups[0]
	}
}

var groupName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,63}$`)

// Begin a call; method is one of a fixed set, never as the client wrote it.
func (r *Reporter) Begin(ctx context.Context, protocol, kind, method string) *Call {
	metrics.StreamsOpen.WithLabelValues(protocol).Inc()
	if r != nil {
		r.open.Add(1)
	}
	return &Call{reporter: r, protocol: protocol, kind: kind, method: method, started: time.Now(), ctx: ctx,
		span: trace.SpanFromContext(context.Background())}
}

// Trace starts the call's span under the client's trace, when the client sampled it and the destination takes traces,
// and says what the node is to be sent as the call's trace: nil means as the client sent it.
func (c *Call) Trace(parent trace.SpanContext) map[string]string {
	if c.reporter == nil || !parent.IsSampled() {
		return nil
	}
	ctx, span := c.reporter.Audit.Tracer().Start(trace.ContextWithRemoteSpanContext(c.ctx, parent),
		"hugr.front "+c.protocol+" "+c.method, trace.WithSpanKind(trace.SpanKindServer))
	if !span.IsRecording() {
		return nil
	}
	c.ctx, c.span = ctx, span
	out := map[string]string{"traceparent": audit.Traceparent(ctx)}
	if state := span.SpanContext().TraceState().String(); state != "" {
		out["tracestate"] = state
	}
	return out
}

// Node says on the span that a node was chosen, or answered.
func (c *Call) Node(event string, n *fleet.Node) {
	if c.span.IsRecording() {
		c.span.AddEvent(event, trace.WithAttributes(attribute.String("hugr.node", n.Label)))
	}
}

// Sent counts bytes of the answer the client was sent.
func (c *Call) Sent(n int) { c.bytes += int64(n) }

// Reseated: a node refused the call by its placement, and another is tried.
func (c *Call) Reseated(n *fleet.Node, reason string) {
	metrics.Reseats.WithLabelValues(reason).Inc()
	c.Node("re-seated", n)
	if c.reporter == nil {
		return
	}
	c.reporter.Audit.Emit(c.ctx, audit.Event{Kind: "front.reseat", ReasonCode: reason, Actor: audit.Front,
		Group: n.Group(), Node: n.Label, Attrs: []audit.Attr{audit.String("hugr.protocol", c.protocol)}})
	if c.reporter.Log != nil {
		c.reporter.Log.Info("re-seat", "protocol", c.protocol, "node", n.Label, "reason", reason)
	}
}

// Moved: the call took its session from a node to another one (spec 040).
func (c *Call) Moved(from, to *fleet.Node) {
	c.Node("session moved", to)
	if c.reporter == nil {
		return
	}
	c.reporter.Audit.Emit(c.ctx, audit.Event{Kind: "front.move", ReasonCode: "draining", Actor: audit.Front,
		Group: to.Group(), Node: to.Label, Attrs: []audit.Attr{audit.String("hugr.protocol", c.protocol),
			audit.String("hugr.from_node", from.Label)}})
	if c.reporter.Log != nil {
		c.reporter.Log.Info("session moved", "protocol", c.protocol, "from", from.Label, "to", to.Label,
			"reason", "draining")
	}
}

// End the call once: a second end changes nothing. n is nil for a call that reached no node.
func (c *Call) End(outcome string, n *fleet.Node) {
	if c.ended {
		return
	}
	c.ended = true
	if c.reporter != nil {
		defer c.reporter.open.Add(-1) // once its record is queued
		if outcome == ClientGone && c.reporter.cutting.Load() {
			outcome = FrontStopped
		}
	}
	took := time.Since(c.started)
	metrics.StreamsOpen.WithLabelValues(c.protocol).Dec()
	metrics.Calls.WithLabelValues(c.protocol, outcome).Inc()
	metrics.Seconds.WithLabelValues(c.protocol, c.kind).Observe(took.Seconds())
	label, group := "", c.group
	if n != nil {
		label, group = n.Label, n.Group()
	}
	w, bad := wrong[outcome]
	if c.span.IsRecording() {
		c.span.SetAttributes(attribute.String("hugr.outcome", outcome), attribute.String("hugr.node", label),
			attribute.String("hugr.group", group), attribute.Int64("hugr.bytes", c.bytes))
		if bad {
			c.span.SetStatus(otelcodes.Error, w.reason)
		}
	}
	c.span.End()
	if c.reporter == nil {
		return
	}
	if bad {
		c.reporter.Audit.Emit(c.ctx, audit.Event{Kind: "front.call", Outcome: w.outcome, ReasonCode: outcome,
			Reason: w.reason, Actor: audit.Front, Group: group, Node: label, Attrs: []audit.Attr{
				audit.String("hugr.protocol", c.protocol), audit.String("hugr.call", c.kind),
				audit.String("hugr.method", c.method), audit.Int("hugr.bytes", c.bytes),
				audit.Int("hugr.duration_ms", took.Milliseconds())}})
	}
	if log := c.reporter.Log; log != nil {
		level := slog.LevelDebug
		if bad {
			level = slog.LevelWarn
		}
		log.Log(context.Background(), level, "call", "protocol", c.protocol, "method", c.method, "node", label,
			"outcome", outcome, "bytes", c.bytes, "ms", took.Milliseconds())
	}
}

// ServerLog is Go's HTTP server's own log as the front's: what kind of line it was, without the client's address and the
// words, which may quote what the client sent.
func ServerLog(to *slog.Logger) *log.Logger { return log.New(serverLines{to}, "", 0) }

type serverLines struct{ to *slog.Logger }

func (s serverLines) Write(line []byte) (int, error) {
	switch {
	case bytes.Contains(line, []byte("TLS handshake error")):
		s.to.Debug("http server", "reason", "a client's TLS handshake failed")
	case bytes.Contains(line, []byte("panic serving")):
		s.to.Error("http server", "reason", "a handler panicked")
	default:
		s.to.Warn("http server", "reason", "another error")
	}
	return len(line), nil
}
