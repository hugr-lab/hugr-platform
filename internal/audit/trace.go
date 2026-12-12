package audit

import (
	"context"
	"crypto/rand"

	"go.opentelemetry.io/otel/trace"
)

// StartTrace begins a trace for a console action: its records carry it, and a statement it runs on a node carries it
// as acl_traceparent, so acl's records of that statement share the trace id (spec 022). A context that has a trace
// keeps it.
func StartTrace(ctx context.Context) context.Context {
	if trace.SpanContextFromContext(ctx).IsValid() {
		return ctx
	}
	var tid trace.TraceID
	var sid trace.SpanID
	_, _ = rand.Read(tid[:])
	_, _ = rand.Read(sid[:])
	sc := trace.NewSpanContext(trace.SpanContextConfig{TraceID: tid, SpanID: sid, TraceFlags: trace.FlagsSampled})
	return trace.ContextWithSpanContext(ctx, sc)
}

// Traceparent is the W3C traceparent of the context's trace ("" when it has none).
func Traceparent(ctx context.Context) string {
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsValid() {
		return ""
	}
	return "00-" + sc.TraceID().String() + "-" + sc.SpanID().String() + "-" + sc.TraceFlags().String()
}
