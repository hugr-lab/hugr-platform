# Observability

Two parts of the platform send telemetry over OTLP: the nodes, through acl-otel, and the orchestrator, with its own
audit and counters. Each has its own destination setting. Point both at the same OpenTelemetry Collector to read them
together.

| what | sent by | set where |
| --- | --- | --- |
| duckdb-acl's audit, its counters, tresor's events, traces, lineage | every node (acl-otel) | the cluster profile: `acl_otel_*` settings, one destination for the cluster |
| the orchestrator's audit records and counters | the operator | the `HugrPlatform`'s `spec.telemetry` |

## The nodes: acl-otel

acl-otel is built into every node. It exports nothing until a destination is set. The destination is the cluster's:
one for every node, set in the cluster profile without `IN GROUP` (a group's item for it is refused). Setting an
endpoint is a data path, so it needs the `passthrough` bundle.

```sql
CLUSTER SET acl_otel_endpoint = 'https://otel-collector.observability.svc:4318';
CLUSTER SET acl_otel_protocol = 'http/protobuf';
CLUSTER SET acl_otel_certificate = '/etc/hugr/ca/ca.crt';
-- every decision, allowed or refused, as a record
CLUSTER SET acl_otel_level_rules = '[{"level": "decisions"}]';
CLUSTER SET acl_otel_metrics_interval = 10;
```

This is the demo's profile (`test/demo/lib/telemetry.sh`, which writes the same items with an `ACL ADMIN` prefix).

- **The collector's certificate** is verified by the platform's CA bundle. The nodes read it at
  `/etc/hugr/ca/<key>`, the key of `spec.caBundle.configMapRef`. With the chart's bundle that is
  `/etc/hugr/ca/ca.crt`. A collector's private CA goes into the bundle (the chart's `caBundle.extra`).
- **acl-otel's other settings** (batching, intervals, series, rules) may be a group's.
- **No credential in the profile.** acl-otel takes a header credential only from the node's environment
  (`OTEL_EXPORTER_OTLP_HEADERS`), and the operator sets none on the node pods. A collector the nodes send to takes
  their records without a credential; limit who may reach its receiver at the network.
- **A lineage backend** (`acl_otel_lineage`, `acl_otel_lineage_endpoint`) is set the same way. Its key is a tresor
  secret named by `acl_otel_lineage_secret`, never a value in the profile. See [Debugging a pipeline](../etl/debugging.md).

What the nodes send:

- duckdb-acl's audit events, as log records;
- duckdb-acl's and tresor's counters, as metrics. acl-otel's own `acl_otel.healthy` and `acl_otel.export_errors` say
  whether its export works;
- tresor's events (a lookup, a session's delegation grant), as log records. A statement a service's pool ran for a
  user names the pool: `acl.actor.*` on acl's records, `tresor.actor` and `tresor.actor_session` on tresor's (see
  [A service's pool](../connect/front.md#a-services-pool-statements-as-its-users));
- traces and OpenLineage events, when they are switched on.

The records' fields, the levels and the metric names are acl-otel's and duckdb-acl's:
[acl-otel](https://hugr-lab.github.io/acl-otel/) and duckdb-acl's
[observability](https://hugr-lab.github.io/duckdb-acl/observability/). The profile's statements are in
[Node groups and the cluster profile](../node/cluster.md#cluster-profile).

## The orchestrator's audit

The orchestrator records what no node sees:

- changes to the platform's resources, from the console, `kubectl` or GitOps, with who made them;
- its own decisions: autoscaling, drains, rollouts, the upgrade's phases;
- its refusals, at the console and at the node API;
- the extension store's work.

What the console runs as SQL on a node is duckdb-acl's to audit there.

### The destination

```yaml
# the hugr-platform chart's values (the umbrella: under hugr-platform:)
platform:
  spec:
    telemetry:
      endpoint: https://otel-collector.observability.svc:4318
      protocol: http/protobuf          # or grpc
      auth: otel-destination           # optional: a tresor secret of type http
      resourceAttributes: {deployment.environment: prod}
```

- **`endpoint`** is https. For `http/protobuf` (the default) it is the base the signals' paths (`/v1/logs`,
  `/v1/metrics`, and the front's `/v1/traces`) are added to; for `grpc`, the host and port. TLS is verified by the platform's CA bundle.
- **`auth`** is optional: the name of a tresor secret of type `http`, with `bearer_token`, or `extra_http_headers`
  for a key in a header. The operator reads it with its projected ServiceAccount token, as the role
  `hugr-orchestrator` (`spec.operator.tresorRole`). tresor gives it that role by the cluster issuer's `role_rules`;
  the umbrella writes the rule for its own tresor. Grant the secret's `use` to `role:hugr-orchestrator`
  (and to [the front's role](#the-fronts-telemetry)). The
  credential is read when the exporter connects, and again after a 401, so a rotation in tresor is picked up.
- **`resourceAttributes`** are added to every record's and metric's resource.
- **Empty**, nothing leaves the operator. Its records are counted as dropped, cause `no exporter`.
- **A change takes effect without a restart:** the exporter is replaced.

### The records

A record is shaped like acl-otel's, so one query reads both.

- **Severity:** INFO when done, WARN when refused, ERROR when the orchestrator failed.
- **Body:** `<kind> <done|refused|failed>`, then `: <reason>`. A reason is a fixed sentence.
- **Resource:** `service.name = hugr-orchestrator`, `service.instance.id` (the operator's pod),
  `k8s.namespace.name`, `hugr.platform`, and `resourceAttributes`.
- **Attributes**, each only when the event has it:
  - the event: `hugr.kind`, `hugr.outcome`, `hugr.reason_code`, `hugr.reason`;
  - who: `hugr.actor` (`person`, `kubernetes`, `orchestrator` or `node`), `hugr.subject` (a person's `<iss>|<sub>`,
    a Kubernetes user's name, a node's pod), `hugr.via` (`console`, `api` or `node-api`);
  - what: `hugr.resource`, `hugr.group`, `hugr.pod`, `hugr.node`, `hugr.change` (the changed fields as
    `{field: [old, new]}` JSON), and an event's own values such as `hugr.from` and `hugr.to` for a scale;
  - `hugr.seq`: a counter per process.
- **Never on a record:** a token, a credential, a header's value, a secret's material, statement text, a script's
  SQL, a URL's query.

**One trace with the nodes.** A console action starts a trace, and the console's answer names it in its
`traceresponse` header. When the action runs a statement on a node, the console passes the trace as the Flight call's
`traceparent`, so duckdb-acl's records of that statement share its trace id.

### The events

| kind | when |
| --- | --- |
| `console.signin` | a token the console has not seen is accepted by a node, once per token |
| `console.unauthenticated` | the nodes refuse a token |
| `console.refused` | a person asks the console for something they have no right to |
| `group.create`, `group.change`, `group.delete` | the console writes a `HugrNodeGroup` |
| `resource.change` | a `HugrNodeGroup` or the `HugrPlatform` is created, changed or deleted through the Kubernetes API |
| `group.refused` | the plan refuses a group |
| `autoscale` | a group's replicas change, with from, to and the reason |
| `drain` | a node is marked for a scale-down drain |
| `demand` | the operator starts a node for a client the front holds |
| `rollout` | a group's pods are replaced: a restart, a new image or extension set, a new size, an upgrade's step |
| `upgrade.phase` | an upgrade enters a phase, with its target and reason |
| `node.refused` | the node API refuses a token, a pod, or a heartbeat for another node |
| `node.bootstrap` | a pod's bootstrap document cannot be made |
| `source.refresh` | someone resets a source's caches through the console or its API |
| `extension.source`, `extension.fetch`, `extension.ensure`, `extension.set`, `extension.key`, `extension.source.unusable` | the extension store's work |

- **`resource.change`** is recorded by the operator's webhooks, which see the API server's user.
  - A group's create or change is judged by the validating webhook, and a refused one is recorded as refused.
  - The `HugrPlatform`'s changes and a group's delete pass a webhook that only records and refuses nothing. While
    the operator is down they pass unrecorded.
  - A dry run, and an update that changes nothing in the spec, are not recorded.
- **The console's writes and the autoscaler's** are recorded once, where they are made (`group.*`, `autoscale`).
- **Heartbeats and successful bootstraps** are counted, not recorded.

The Kubernetes API's own audit log stays the authoritative trail of resource changes. These records are what the
platform's administrators can read.

### The counters

| metric | what | attributes |
| --- | --- | --- |
| `hugr.audit.records` | audit records, by kind and outcome | `hugr.kind`, `hugr.outcome` |
| `hugr.audit.dropped` | records dropped | `cause`: `queue full`, `no exporter`, `export failed` |
| `hugr.audit.healthy` | 1 while the last export succeeded | |
| `hugr.groups` | the node groups of the namespace | |
| `hugr.nodes` | the nodes by the state their Lease says | `state`: `live`, `draining`, `lost` |
| `hugr.autoscale.decisions` | the autoscaler's decisions | |
| `hugr.upgrade.phase` | 1 for the phase the latest node image rollout is in | `hugr.platform`, `hugr.phase` |
| `hugr.policy.notices` | policy-write notices | `direction`: `reported`, `relayed` |
| `hugr.policy.listeners` | the nodes' long polls open on the replica | |
| `hugr.extensions.ensures` | the nodes' extension ensures | `outcome` |
| `hugr.extensions.fetches` | fetches from the extension sources | `source`, `outcome` |
| `hugr.extensions.store` | the store's size | `what`: `sets`, `entries`, `bytes` |

The fleet's metrics (`hugr.groups`, `hugr.nodes`, `hugr.upgrade.phase`) and the store's size come from the leader
alone. The rest are per replica.

The operator also serves controller-runtime's Prometheus metrics, over https, to a caller Kubernetes allows to get
`/metrics`.

### Is the export healthy

The audit is best effort. It never makes a reconcile, a console answer or a node wait. It is not a tamper-proof log.

- **Records wait for the destination.** While it cannot be reached, its certificate is not trusted or its credential is
  not readable yet, a replica keeps up to 4096 records and sends them within half a minute once it can. A
  record may arrive twice, with the same number.
- **What is dropped, and counted by cause:** a record that finds the queue full, a batch the destination answered it
  does not take (a 400 or a 500, say), what a replica could not send as it ends, and everything while
  `spec.telemetry` names no destination.
- **Metrics and spans** are not kept: what a failed export carried is gone.

`status.telemetry` of the `HugrPlatform` says how the export goes, as the leader sees it: `healthy`, `lastError` (a
fixed sentence and a status code), and `dropped`. The console shows it too.

```sh
kubectl -n hugr get hugrplatform hugr -o jsonpath='{.status.telemetry}'
```

## The front's telemetry

The front sends its metrics, records and spans to the same destination, `spec.telemetry`: every client call goes through
it, so this is where a call that failed between a client and a node shows. A change of `spec.telemetry` rolls the front.

**Its credential.** With `auth`, the front reads the secret from tresor for itself, by its own ServiceAccount token, as
the role `hugr-front`. The umbrella writes that role's rule for its own tresor; another tresor needs
`{subject: "system:serviceaccount:<namespace>:hugr-front", roles: [hugr-front]}` in the cluster issuer's `role_rules`.
Grant the secret's `use` to `role:hugr-front` beside `role:hugr-orchestrator`, and nothing else to that role.

**Resource:** `service.name = hugr-front`, `service.instance.id` (the front's pod), `k8s.namespace.name`,
`hugr.platform`, and `resourceAttributes`.

| metric | what | attributes |
| --- | --- | --- |
| `hugr.front.calls` | calls by how they ended | `protocol`, `outcome` |
| `hugr.front.call.duration` | seconds to the answer's end (a histogram) | `protocol`, `kind`: `connect`, `statement`, `fetch`, `other` |
| `hugr.front.reseats` | calls placed on another node after a refusal | `reason` |
| `hugr.front.streams.open` | calls open now | `protocol` |
| `hugr.front.bytes` | bytes forwarded | `protocol`, `direction` |
| `hugr.front.nodes` | the nodes as the front sees them | `group`, `state` |
| `hugr.front.telemetry.records`, `.dropped`, `.healthy` | the export's own counters, as the orchestrator's | |

The outcomes of a call:

| outcome | what happened | record |
| --- | --- | --- |
| `routed`, `seated`, `re-seated` | a node answered, whatever it answered | |
| `moved` | a node answered a call that took its session from a draining node to this one | `front.move` |
| `client_gone` | the client left before its answer ended | |
| `node_closed` | the node ended a TDS client's connection: its session ended, or the node went | |
| `front_stopped` | the front was stopped and cut the call after its drain (30 s; `tdsDrainSeconds` for TDS) | ERROR |
| `answer_cut` | the node's answer broke off after it began | ERROR |
| `upstream_error` | the node did not answer | ERROR |
| `unknown_label` | a quack call names a node that is not in the fleet, as after the loss of a node with clients on it: the client has to connect again. `hugr.node` is the node that answered it so | WARN |
| `no_node` | no node of the group could take a new session | WARN |
| `holder_gone` | the node holding the call's ticket or prepared statement has left | WARN |
| `refused` | not a message the front takes | WARN |

**Records:** `front.call` for each outcome above that has one, `front.reseat`, `front.move` (`hugr.node` the new node,
`hugr.from_node` the one left), and `front.start`, `front.drain`, `front.stop`. A `front.call` has `hugr.protocol`,
`hugr.call` (the kind), `hugr.method`, `hugr.group`, `hugr.node`, `hugr.bytes` (sent to the client) and
`hugr.duration_ms`. No signal of the front's holds a token, a cookie, a connection id, statement text or a client's
address.

**Traces.** A Flight call whose client sends a sampled `traceparent` gets a span, `hugr.front flight <method>`, as the
child of the client's. The node is sent the front's `traceparent`, so the client, the front and the node share one
trace. Without a `traceparent` the front starts none. quack's client sends no trace, so its calls have metrics and
records alone, as TDS's do: a connection is two calls there, its `login` and the `session` after it.

## Links from the console

The console can link out to a telemetry backend and a lineage backend: `spec.console.links`, each with a `kind`
(`telemetry` or `lineage`), a `name` shown as "Open in `<name>`", and an https URL template. In the template
`{node}`, `{group}`, `{session}` and `{trace}` are replaced. The console queries none of them.
