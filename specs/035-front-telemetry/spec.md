# Spec 035: the front's telemetry

- **Status**: implemented (2026-12-22)
- **Date**: 2026-12-22

## Summary

The front sends metrics, logs and traces to the platform's telemetry destination, where the orchestrator (spec 022) and
the nodes already send theirs. An answer that breaks off counts as a failure and says which side broke it.

## Problem

Every client call goes through the front, and the platform's telemetry shows nothing of it.

- **The metrics stay in the pod.** The front has Prometheus counters on an internal port; no part of the platform
  collects them. Its log goes to stderr only.
- **A broken answer is not counted at all.** Found by the load run (spec 034): the front cut up to half of a client's
  large reads, and no counter moved. `httputil.ReverseProxy` ends such a call with a panic, so the call's own line and
  counter are skipped; only an unstructured line of Go's stays in stderr.
- **No link between a client and a node.** A slow call shows on the node as a fast statement, and nothing says where the
  rest of the time went.

## Design

### The destination

- **`spec.telemetry`, the same field.** The operator passes its endpoint, protocol and resource attributes to the
  front's Deployment. Empty: nothing leaves the process, as now.
- **The credential comes from tresor, for the front itself.** When `spec.telemetry.auth` names a secret, the front reads
  it with its own ServiceAccount token under a role of its own, `hugr-front` (the umbrella writes the rule on the
  front's exact subject, as it does for the operator). The administrator grants that role `use` on that one secret. The
  front has no other right in tresor, and nothing is stored in Kubernetes.
- **One exporter for both.** The operator's exporter (`internal/audit`, its sink) becomes a package both use: TLS by the
  platform's CA, the credential read again after a 401, a queue that never makes a call wait.
- **Resource**: `service.name = hugr-front`, `service.instance.id` the pod, `k8s.namespace.name`, `hugr.platform`, then
  `resourceAttributes`.

### Metrics

The present ones (`hugr_front_*`) go out over OTLP under OTel names; the Prometheus port stays.

| metric | labels |
| --- | --- |
| `hugr.front.calls` | protocol, outcome |
| `hugr.front.call.duration` (histogram) | protocol, kind (connect, statement, fetch, other) |
| `hugr.front.reseats` | reason |
| `hugr.front.streams.open`, `hugr.front.bytes` | protocol; and direction |
| `hugr.front.nodes` | group, state |

Three outcomes are new:

- `answer_cut`: the node's answer broke off after it began, with the client still there;
- `client_gone`: the client left before its answer ended;
- `front_stopped`: the front was stopped and cut the call itself, after its drain.

All apply to quack and to Flight. A label is never a client's text: outcomes, reasons and kinds are fixed sets, groups
are the fleet's.

### Logs

- A record for each event worth a look: a cut answer, a node that did not answer, no node for a group, a call to
  a node that is gone (`unknown_label`), a refused message (WARN or ERROR); a re-seat and the front's start, drain and stop (INFO).
- Attributes: protocol, kind, group, node, outcome, reason code, bytes sent, duration. Today's line per call
  (`call … routed`) goes to debug: a large read is thousands of FETCHes, and the metrics count them.
- Go's own lines (`ReverseProxy`, the HTTP server's errors) go through the same logger, as structured lines.

### Traces

- **Flight only, for now.** A Flight client sends `traceparent` as call metadata and the node's door takes it. quack's
  client sends none: its trace is the session's `acl_traceparent` setting, which only the node sees. For quack the metrics
  and records above answer.
- **A Flight call with a `traceparent` gets a span**: the choice of the node, the wait for one, the time to the node's
  first answer, the end.
- **The client's trace goes on.** With a `traceparent` from the client, the front's span is its child, and the node gets
  the front's `traceparent`, so client, front and node share one trace. The client's sampling decision is kept.
- **Without one the front starts no trace** and passes the call as it came. The node then decides as it does today.

### Reading it

A saved query set beside spec 034's: cut answers by node, calls by outcome, the front's part of a slow statement.

## Security

- No token, cookie, header value, connection id, statement text or client address leaves the front: spec 002's rule for
  its log holds for every signal. A `traceparent` is checked for its form before it is used.
- The credential is read from tresor, kept in memory only, and never logged; an exporter's error is reduced to a fixed
  sentence and a status code.
- The role `hugr-front` reads one secret by grant. A front taken over could send false telemetry, and read nothing else.
- Telemetry never holds a call up: a full queue drops the record and counts it; a span is dropped uncounted.

## Testing

- **Unit**: a node that breaks off mid-answer counts `answer_cut` with one record, a client that leaves `client_gone`
  with none (it is no fault of the platform's), on both doors; no secret on any signal (a captured exporter); a client's `traceparent` reaches the node as the
  child's; a malformed one is dropped; a full queue does not delay a call.
- **envtest**: `spec.telemetry` reaches the front's Deployment, and its change rolls the front.
- **The demo**: the front's metrics arrive in the collector; one traced Flight statement has the front's and the node's
  spans in one trace; the secrets' scan covers the front's records.
- **On AKS (spec 034)**: the front shows in Application Insights beside the nodes and tresor. Run on 2026-12-22: its
  metrics, records and spans arrived, and a traced statement had the client's trace on the front and on the node.

## Alternatives considered

- **The collector scrapes the front's Prometheus port.** Metrics only, and each platform would have to configure it.
- **The front uses the operator's credential from a Kubernetes Secret.** A secret stored outside tresor.

## Follow-ups

- quack's trace: the front could take it from a header once duckdb's client can send one per statement.
- The console's fleet page shows the front's health and its cut answers.
