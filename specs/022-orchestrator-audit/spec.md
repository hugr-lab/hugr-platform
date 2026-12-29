# Spec 022: the orchestrator's audit through OpenTelemetry

- **Status**: implemented (2026-12-12; accepted 2026-12-11)
- **Date**: 2026-12-11

## Summary

The orchestrator sends what it does and what it refuses to the platform's telemetry destination. Here the
orchestrator is the operator's process: its controllers, its webhook, its node API and its console.
- **Records** are OTLP log records shaped like acl-otel's.
- **Counters** are OTLP metrics.

It records only what no node sees:
- changes to the platform's resources, from the console, `kubectl` or GitOps, with who made them;
- its own decisions: autoscale, drains, rollouts, the upgrade's phases;
- its refusals at the console and at the node API;
- the extension store's work (spec 021).

What the console runs as SQL on a node is acl's to audit there. The console passes its trace with the statement, so
the two records link. The owner, 2026-12-11: the orchestrator's events, its extension work among them, go to the OTel
audit too.

## Problem

- **Its log is the only trace.** The orchestrator's actions show only in its pod's log ("autoscale", "node refused",
  "group refused by the plan"). That log rotates, needs `kubectl` access, and is not where the nodes' audit goes
  (spec 018: the collector).
- **No who.** A group created, resized or deleted in the console leaves no record of the person. One changed with
  `kubectl` leaves none the platform's administrators can read: the Kubernetes API's audit log is the cluster's, and
  often out of their reach on a managed cluster.
- **No history.** The upgrade's phases, a failed canary and a blocked rollout live in `status`, which keeps only the
  last state.
- **No place for spec 021.** The extension store's events (what was fetched, from where, at whose request, what was
  refused) need a destination.

## Design

### The destination

- **`spec.telemetry`** in the HugrPlatform resource:
  - `endpoint`: https;
  - `protocol`: `http/protobuf` (the default) or `grpc`;
  - `auth`: optional, a tresor secret's name, of type `http` (`bearer_token`, or `extra_http_headers` for a key in a
    header). The operator reads it with its tresor role, as it reads a source's in spec 021:
    - its projected ServiceAccount token is the bearer (the chart's `operator.tresor.audience`, the cluster issuer's
      audience in tresor), tresor at `spec.tresor.host`, verified by the CA bundle;
    - the role is `spec.operator.tresorRole` (default `hugr-orchestrator`), which tresor gives by the cluster issuer's
      `role_rules` on the operator's exact subject. The umbrella writes that rule for its own tresor.
  - `resourceAttributes`: added to every record's resource.

  TLS uses the platform's CA bundle.
- **Empty means inert.** Nothing leaves the process. Records are counted as dropped, cause "no exporter", as
  acl-otel counts them. The operator's own log keeps its lines.
- **A change takes effect without a restart.** The exporter is replaced. The credential is read from tresor when the
  exporter connects, and again after a 401, so a rotation in tresor is picked up.
- **The nodes' destination stays the cluster profile's** (hugr-node spec 005; the demo's in spec 018). Feeding the
  nodes from the same field is a follow-up.

### The record

It is shaped like acl-otel's (its logs.md), so one query reads both.
- **Severity.**
  - INFO: done.
  - WARN: refused (a person without the right, a node's token, a change the plan refuses, a source's signature).
  - ERROR: the orchestrator failed (a fetch, a write it could not make).
- **Body.** `<kind> <done|refused|failed>`, then `: <reason>`. A reason is a fixed sentence and carries no value.
- **Resource:**
  - `service.name = hugr-orchestrator`;
  - `service.instance.id`: the operator's pod;
  - `k8s.namespace.name`;
  - `hugr.platform`: the HugrPlatform's name;
  - `spec.telemetry.resourceAttributes`.
- **Attributes**, each present only when the event has it:
  - **the event:** `hugr.kind`, `hugr.outcome`, `hugr.reason_code`, `hugr.reason`;
  - **who:**
    - `hugr.actor`: `person`, `kubernetes`, `orchestrator` or `node`;
    - `hugr.subject`:
      - for a person, `<iss>|<sub>`, acl's form, which the console already keeps;
      - for a Kubernetes user, the API server's name for them;
      - for a node, its pod;
    - `hugr.via`: `console`, `api` or `node-api`;
  - **what:**
    - `hugr.resource`: kind and name;
    - `hugr.group`, `hugr.pod`, `hugr.node`;
    - `hugr.change`: the changed fields as `{field: [old, new]}` JSON. The resources hold names and sizes, never a
      credential (spec 001). Like acl's lists, it is cut at whole fields, and the last entry says how many were left
      out;
    - the event's own measurements, such as `hugr.from` and `hugr.to` for a scale;
  - **`hugr.seq`:** a counter per process, as acl's `acl.seq`.
- **Trace.**
  - A console action starts a trace, and its records carry it. The console's answer names it in its `traceresponse`
    header (W3C trace context).
  - When the action runs a statement on a node, the console sends the trace as the Flight call's `traceparent`
    header, which the node's door takes as the statement's (duckdb-acl's observability page). acl's records of that
    statement share the trace id.
  - A node API request carries no trace.
- **Never on a record**, as acl's spec 069:
  - a token, a credential, a header's value or a secret's material;
  - statement text or a script's SQL;
  - a URL's query.

### The events

| kind | when | who |
| --- | --- | --- |
| `console.signin` | a token the console has not seen is accepted by a node, with its bundles, once per token | person |
| `console.unauthenticated` | the nodes refuse a token | — |
| `console.refused` | a person without the right asks for a route: any 403 the console answers them | person |
| `group.create`, `group.change`, `group.delete` | the console writes a HugrNodeGroup | person, `via=console` |
| `resource.change` | a HugrNodeGroup or the HugrPlatform is created, updated or deleted through the API | kubernetes, `via=api` |
| `group.refused` | the plan refuses a group (when the refusal starts or its reason changes) | orchestrator |
| `autoscale` | a group's replicas change, with from, to and the reason | orchestrator |
| `drain` | a node is marked for a scale-down drain | orchestrator |
| `demand` | the operator answers a front's demand by starting a node | orchestrator |
| `rollout` | a group's pods are replaced: a restart, a new image or set, a new size, an upgrade's step | orchestrator |
| `upgrade.phase` | Preconditions, Canary, Groups, Complete, Blocked or Paused, with the target and the reason | orchestrator |
| `node.refused` | the node API refuses a token, a pod or a heartbeat for another node | node |
| `node.bootstrap` | a pod's document cannot be made (incomplete) | node |
| `extension.*` | spec 021's events | as there |

- **`resource.change`** is recorded by the webhook, which sees the API server's user.
  - A recording webhook gains HugrPlatform (create, update, delete) and a HugrNodeGroup's delete. It only records, with
    `failurePolicy: Ignore`: while the operator is down they are not recorded, and nothing is refused for it.
  - The HugrNodeGroup validation keeps `fail`, and records its verdict: a refused change is `resource.change` refused.
  - The console's own writes, and the autoscaler's, reach the webhook as the operator's ServiceAccount. They are
    recorded once, where they are made (`group.*`, `autoscale`).
  - A dry run, and an update that changes no field of the spec, are not recorded (`sideEffects: NoneOnDryRun`).
- **`rollout`** is the orchestrator's doing, recorded when the Deployment it applies replaces the pods. Who asked is
  recorded where they asked (`group.change`, `resource.change`).
- **Not records, only counters:** heartbeats, bootstraps that succeed, and ensures answered "present" (spec 021).
- **Writers.**
  - The controllers' events come from the leader alone, so two replicas never write one event twice.
  - A console, webhook or node API event comes from the replica that served it.

### Metrics

On the same destination:
- `hugr.audit.records` by kind and outcome, `hugr.audit.dropped` by cause (queue full, no exporter, export failed),
  and `hugr.audit.healthy`;
- the fleet, from the leader alone: `hugr.groups`, `hugr.nodes` by state (live, draining, lost),
  `hugr.autoscale.decisions`, and the upgrade's phase (`hugr.upgrade.phase`);
- spec 021's extension store metrics.

controller-runtime's Prometheus endpoint stays as it is.

### Delivery

- **OpenTelemetry Go**, the version the module already pins (1.44):
  - logs: its logs SDK (a v0.x module; its log signal is beta there), a batch processor, the OTLP log exporter for
    HTTP or gRPC;
  - metrics: a periodic reader.
- **It never waits.** A reconcile, a console answer or a node API answer never waits on the export. A full queue
  drops the record and counts it. Nothing is retried after a restart.
- **Records wait for the destination.** One not known yet, not set up yet (the CA bundle's ConfigMap not written, the
  credential not granted) or not reachable keeps the records in the queue, and a batch it did not take is sent again:
  after a second, then twice as long, to ten. Dropped is only what the destination answered it does not take (OTLP's
  non-retryable answers), what finds the queue full, and what is left as the process ends. A batch sent again may
  arrive twice, with the same `hugr.seq`.
  - Why: at a first install the operator reads the CA bundle it writes itself. A first look before the write took the
    system's roots, so a collector behind the platform's CA refused everything for 15 seconds - the extension store's
    first fetches among it. OTLP/HTTP's own retry does not cover a refused connection or handshake.
- **Status.** `status.telemetry`, the leader's, written when it changes, holds:
  - `healthy`;
  - `lastError`: a fixed sentence and a status code, never the exporter's own text (which names the URL and may quote
    the destination's answer);
  - `dropped`: every cause together.

  The console's fleet page shows it.
- **Before a replica reads its destination** (its first seconds) a record waits in the queue.

### The charts and the demo

- **The hugr-platform chart:** `platform.spec.telemetry`, empty by default.
- **The umbrella:** the same, passed through. The destination's credential is a tresor secret, seeded like a source's
  (spec 021, tresor-server spec 044) and granted to `role:hugr-orchestrator`.
- **The demo:** platform A's `spec.telemetry` is spec 018's collector (https, the run's CA). Its checks
  (`check_orchestrator_audit`):
  - a group changed in the console arrives as `group.change`, with the person's subject and the change;
  - the same group changed with `kubectl` arrives as `resource.change`, with the Kubernetes user;
  - a console action's statement on a node (the person's rights, read for a token it has not seen) shares the trace id
    the console's answer names with acl's record of it;
  - the autoscaler's decisions arrive; the orchestrator's counters say healthy and nothing lost, as `status.telemetry`
    does;
  - spec 021's `extension.fetch` records arrive (with spec 021);
  - `check_no_secrets` finds nothing of the run's in the collector's files.

## Security

- **No secret on a record.** No token, credential, header value or secret material, and no statement text or script
  SQL. A reason is a fixed sentence. `hugr.change` carries a resource's fields, and the resources hold names, never
  credentials. A tresor secret appears only by its name.
- **The destination's credential** lives only in tresor and is read with the operator's role. It is kept in memory
  only, and never logged: an exporter's error is stripped of URL queries and headers before it reaches the log or
  `status`.
- **Who reads the audit** is whoever reads the destination. The console only links to it (spec 003) and proxies
  nothing of it.
- **The webhook's port is the cluster's.** The API server is no pod a NetworkPolicy can name, so the webhook listens to
  the cluster, and it does not authenticate its caller. A forged admission review sent to it can add a
  `resource.change` record, never change a resource: the recording webhook allows everything, and the validation's
  verdict reaches only the forger.
- **Best effort, counted.** As acl-otel's, the audit can drop under pressure or while the destination is down, and
  every drop is counted.
  - It is not a tamper-proof log.
  - For resource changes, the Kubernetes API's own audit log stays the authoritative trail. The records here are what
    the platform's administrators can read.

## Testing

- **Unit:**
  - each kind's record against a golden: severity, body, attributes;
  - the actor and subject for a person, a Kubernetes user, the orchestrator and a node;
  - `hugr.change` with its cut;
  - **no secret:** a tresor secret's value used as the destination's credential appears in no record, no log line,
    no `status` and no exporter error (a captured log);
  - a full queue drops and counts, a missing destination counts "no exporter", and a changed `spec.telemetry`
    replaces the exporter;
  - **leader only:** with two fake replicas, one controller event makes one record.
- **The webhook:**
  - a change made as a user records `resource.change` with that user;
  - a delete and a HugrPlatform change record, and are never refused for it;
  - the HugrNodeGroup validation's verdicts are unchanged.
- **The console:**
  - each write records once, with the person;
  - a route without the right records `console.refused`;
  - a statement run for an action carries the action's trace, sent as the Flight call's `traceparent`, and the answer
    names it in `traceresponse`.
- **envtest:** a group's create and delete and the platform's change through a real API server reach the webhooks
  and are recorded with its user.
- **The demo:** the checks above.

## Alternatives considered

- **Kubernetes Events.** They are kept about an hour, carry no person for the console's writes, and are not where the
  nodes' audit goes.
- **The collector reading the operator's log (filelog).** It depends on the cluster's log collection and gives no
  structure or actor guarantee. The audit should be explicit records, shaped like acl's.
- **Only the Kubernetes API's audit log.** It is authoritative, but the cluster's. It is often unavailable to a
  managed cluster's platform administrators, and it says nothing of the orchestrator's own decisions.
- **Every console action through a node,** so acl audits it: only the SQL actions pass a node. A group's size or
  image is the orchestrator's.

## Follow-ups

- The nodes' destination from `spec.telemetry`, through the bootstrap document (hugr-node's side). Today it is the
  cluster profile.
- The front's events (demand held, no node) and hugr-init's.
- A collector deployed with the platform when the administrator picks no destination (spec 003's future work).
