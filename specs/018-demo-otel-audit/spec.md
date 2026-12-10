# Spec 018: the demo collects the audit through OpenTelemetry

- **Status**: implemented (accepted 2026-12-10)
- **Date**: 2026-12-10

## Summary

The demo gets an OpenTelemetry Collector in its own namespace. Platform A's nodes send it their telemetry through
acl-otel, which is built into hugr-node and set through the cluster profile:

- acl's audit events, as logs;
- acl's and tresor's counters, as metrics.

New checks read what the collector received. That proves the audit leaves the nodes, carries what it should and no
secret. It also gives the demo a place to see tresor's events: today a refusal of tresor's on a node is visible
nowhere unless the node turns on duckdb's logging.

## Problem

Found on 2026-12-10 in the minikube run of duckdb-acl specs 207 and 208: the IdP refused the nodes' token exchange, so
no session got a delegation grant and a call in the user's context read with no credential. The demo showed nothing of
it:

- tresor emits a `session_grant` error and a `lookup` denial for this. Its events go only to acl-otel's sinks, and
  acl-otel is inert without an endpoint. The demo sets none.
- `acl_metrics()` shows acl's own registry, not tresor's counters.
- `tresor_audit_level` writes only to duckdb's log. The node's configuration is locked, so the log cannot be turned on
  there.

The cause was found only in Keycloak's log. A platform whose audit is not collected cannot show the operator what its
nodes refused, or why.

## Design

- **The collector.** `otel/opentelemetry-collector-contrib`, pinned by version in the demo like cert-manager
  (`OTEL_COLLECTOR_VERSION`).
  - One Deployment in the namespace `observability`, with an OTLP receiver on 4318 (HTTP/protobuf) over TLS. Its
    certificate for `otel-collector.observability.svc` is signed by the run's CA, which the nodes already trust
    through the platform's CA bundle.
  - The `file` exporter writes logs and metrics as OTLP JSON lines to an emptyDir.
  - A `reader` sidecar (busybox) mounts the same emptyDir, so a check can read the files with `kubectl exec`: the
    collector's image has no shell.
  - No Grafana or Loki. Spec 003's "a collector with a UI when the administrator picks no backend" stays future work.
- **The nodes.** At seed, platform A's cluster profile gets the destination. These are cluster-wide items: one
  destination for the cluster, written by passthrough, never `IN GROUP` (hugr-node spec 005).
  - `acl_otel_endpoint = 'https://otel-collector.observability.svc:4318'` and `acl_otel_protocol = 'http/protobuf'`.
  - `acl_otel_certificate`: the node's CA bundle path.
  - `acl_otel_level_rules = '[{"level": "decisions"}]'`: every decision, allowed or refused, becomes a record. It is
    an ordinary profile item. `acl_otel_metrics_interval = 10`.
- **Platform B** stays without telemetry for now. A follow-up may send B to the same collector, with its own resource
  attributes.
- **The checks.** A new step after the console's checks, so the statements it looks for exist:
  1. **Logs.** An analyst's allowed read and a refused one, each found as a log record with the node as its resource
     and `acl.verdict` matching.
  2. **Metrics.** acl's counters arrive, for example `acl.sessions.opened` for a node of a and of b. acl-otel's own
     `acl_otel.healthy = 1` and `acl_otel.export_errors = 0`.
  3. **tresor.** `tresor.events` arrives from a node's lookup. Once the IdP lets the nodes exchange a session's token
     (the parallel work on the platform's side of duckdb-acl spec 207), `tresor.events{kind=session_grant,
     outcome=error}` stays 0.
  4. **No secrets.** `check_no_secrets` also scans the collector's files: no token, no password, no bearer of the run.
     Per duckdb-acl spec 069 no statement text and no claim value appear either, unless named.

## Security

- The collector is the demo's, inside the cluster. It receives over TLS and holds no credential.
- What it keeps is what acl-otel sends:
  - acl's events carry no secret (duckdb-acl spec 069);
  - a claim value appears only when named (acl-otel spec 005);
  - tresor's audit uses its own words only.
- The new check proves this on the run's own output.
- The demo puts no NetworkPolicy on the receiver: any pod of the cluster may send to it. A production collector
  would admit the nodes only, as the node API does.

## Testing

- The demo itself, on kind (CI) and minikube.
- The checks fail if nothing arrives, if a field is missing, or if a secret of the run appears in the collector's
  files.

## Alternatives considered

- **A purpose-built receiver** (hugr-node's e2e has a fake OTLP one). Simpler to read, but not what an operator runs.
- **A full stack (Grafana, Loki, Tempo).** Heavy for the demo, and the choice of backend is spec 003's open question.
- **acl's `acl_audit_events()` through ACL NATIVE.** It shows only acl's ring on one node, not tresor's events. It is
  also not collection.

## Follow-ups

- A NetworkPolicy on the receiver, admitting the nodes' pods only.

- Platform B to the same collector.
- Traces (`acl_otel_traces = 'linked'`) once a caller in the demo sends a `traceparent`.
- tresor's `session_grant` check, after the IdP's token exchange for the nodes.
