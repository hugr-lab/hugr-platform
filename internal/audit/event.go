// Package audit is the orchestrator's audit through OpenTelemetry (spec 022): what the operator's controllers, webhook,
// node API and console do and refuse, as OTLP log records shaped like acl-otel's, and its counters as OTLP metrics. A
// record never waits: a full queue drops it, and every drop is counted. Nothing on a record is a secret - no token,
// credential, header value, statement text or URL query; a reason is a fixed sentence.
package audit

import (
	otellog "go.opentelemetry.io/otel/log"
)

// Outcome is how the event ended.
type Outcome string

// The outcomes, as acl-otel's.
const (
	Done    Outcome = "done"
	Refused Outcome = "refused"
	Failed  Outcome = "failed"
)

// Actor is who the event is of.
type Actor string

// The actors.
const (
	Person       Actor = "person"
	Kubernetes   Actor = "kubernetes"
	Orchestrator Actor = "orchestrator"
	Node         Actor = "node"
	Front        Actor = "front"
)

// The ways an event arrives.
const (
	ViaConsole = "console"
	ViaAPI     = "api"
	ViaNodeAPI = "node-api"
)

// Attr is one of an event's own measurements (hugr.from, hugr.to): a string or an integer.
type Attr struct {
	Key   string
	Str   string
	Int   int64
	IsInt bool
}

// String is a text measurement.
func String(key, value string) Attr { return Attr{Key: key, Str: value} }

// Int is an integer measurement.
func Int(key string, value int64) Attr { return Attr{Key: key, Int: value, IsInt: true} }

// Event is one audit record before it is numbered.
type Event struct {
	Kind    string
	Outcome Outcome
	// ReasonCode is a short code, Reason a fixed sentence: neither carries a value
	ReasonCode string
	Reason     string

	Actor   Actor
	Subject string // a person's <iss>|<sub>, a Kubernetes user's name, a node's pod
	Via     string

	Resource string // kind/name
	Group    string
	Pod      string
	Node     string
	Change   Change
	Attrs    []Attr
}

// severity of an outcome: INFO done, WARN refused, ERROR failed
func severity(o Outcome) (otellog.Severity, string) {
	switch o {
	case Refused:
		return otellog.SeverityWarn, "WARN"
	case Failed:
		return otellog.SeverityError, "ERROR"
	default:
		return otellog.SeverityInfo, "INFO"
	}
}

// Body is the record's body: `<kind> <outcome>`, then `: <reason>`.
func (e Event) Body() string {
	body := e.Kind + " " + string(e.outcome())
	if e.Reason != "" {
		body += ": " + e.Reason
	}
	return body
}

func (e Event) outcome() Outcome {
	if e.Outcome == "" {
		return Done
	}
	return e.Outcome
}

// KeyValues are the record's attributes, each present only when the event has it, hugr.seq last.
func (e Event) KeyValues(seq uint64) []otellog.KeyValue {
	kv := []otellog.KeyValue{otellog.String("hugr.kind", e.Kind), otellog.String("hugr.outcome", string(e.outcome()))}
	add := func(key, value string) {
		if value != "" {
			kv = append(kv, otellog.String(key, value))
		}
	}
	add("hugr.reason_code", e.ReasonCode)
	add("hugr.reason", e.Reason)
	add("hugr.actor", string(e.Actor))
	add("hugr.subject", e.Subject)
	add("hugr.via", e.Via)
	add("hugr.resource", e.Resource)
	add("hugr.group", e.Group)
	add("hugr.pod", e.Pod)
	add("hugr.node", e.Node)
	if len(e.Change) > 0 {
		kv = append(kv, otellog.String("hugr.change", e.Change.JSON(maxChangeBytes)))
	}
	for _, a := range e.Attrs {
		if a.IsInt {
			kv = append(kv, otellog.Int64(a.Key, a.Int))
		} else if a.Str != "" {
			kv = append(kv, otellog.String(a.Key, a.Str))
		}
	}
	return append(kv, otellog.Int64("hugr.seq", int64(seq)))
}

// Record is the event as an OTLP log record.
func (e Event) Record(seq uint64) otellog.Record {
	var r otellog.Record
	sev, text := severity(e.outcome())
	r.SetSeverity(sev)
	r.SetSeverityText(text)
	r.SetBody(otellog.StringValue(e.Body()))
	r.AddAttributes(e.KeyValues(seq)...)
	return r
}
