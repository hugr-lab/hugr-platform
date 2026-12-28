# shellcheck shell=bash
# The demo's telemetry (spec 018). An OpenTelemetry Collector in its own namespace receives platform A's audit from
# acl-otel: acl's events as logs, and acl's and tresor's counters as metrics. acl-otel is built into the node and
# pointed at the collector through the cluster profile. The collector's file exporter writes OTLP JSON lines to an
# emptyDir that a reader container shares, so the checks read exactly what the collector received.

OTEL_COLLECTOR_VERSION="${OTEL_COLLECTOR_VERSION:-0.166.0}"
OTEL_NS=observability
OTEL_HOST="otel-collector.$OTEL_NS.svc"
OTEL_ENDPOINT="https://$OTEL_HOST:4318"

install_collector() {
	step "the collector (spec 018): OpenTelemetry Collector $OTEL_COLLECTOR_VERSION, OTLP over TLS, its files read by the checks"
	local cert
	namespace "$OTEL_NS"
	# the run's CA signs it, as every https server here: the nodes' bundle holds that CA
	ca_cert otel-collector "$OTEL_HOST"
	cert="$(tls_secret "$OTEL_NS" otel-collector-tls otel-collector)"
	k -n "$OTEL_NS" apply -f - >/dev/null <<YAML
apiVersion: v1
kind: ConfigMap
metadata: {name: otel-collector}
data:
  config.yaml: |
    receivers:
      otlp:
        protocols:
          http:
            endpoint: 0.0.0.0:4318
            tls: {cert_file: /tls/tls.crt, key_file: /tls/tls.key}
    exporters:
      file/logs: {path: /data/logs.jsonl}
      file/metrics: {path: /data/metrics.jsonl}
      file/traces: {path: /data/traces.jsonl}
    service:
      telemetry: {logs: {level: warn}}
      pipelines:
        logs: {receivers: [otlp], exporters: [file/logs]}
        metrics: {receivers: [otlp], exporters: [file/metrics]}
        traces: {receivers: [otlp], exporters: [file/traces]}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: otel-collector}
spec:
  replicas: 1
  selector: {matchLabels: {app: otel-collector}}
  template:
    metadata: {labels: {app: otel-collector}}
    spec:
      securityContext: {runAsNonRoot: true, runAsUser: 10001, fsGroup: 10001}
      containers:
        - name: collector
          image: otel/opentelemetry-collector-contrib:$OTEL_COLLECTOR_VERSION
          args: [--config=/conf/config.yaml]
          ports: [{containerPort: 4318}]
          resources: {requests: {cpu: 10m, memory: 64Mi}}
          volumeMounts:
            - {name: conf, mountPath: /conf, readOnly: true}
            - {name: tls, mountPath: /tls, readOnly: true}
            - {name: data, mountPath: /data}
        # the collector's image has no shell: the checks read its files here
        - name: reader
          image: $PROBE_IMAGE
          command: [sleep, "2147483647"]
          resources: {requests: {cpu: 1m, memory: 8Mi}}
          volumeMounts: [{name: data, mountPath: /data, readOnly: true}]
      volumes:
        - {name: conf, configMap: {name: otel-collector}}
        - {name: tls, secret: {secretName: otel-collector-tls}}
        - {name: data, emptyDir: {}}
---
apiVersion: v1
kind: Service
metadata: {name: otel-collector}
spec:
  selector: {app: otel-collector}
  ports: [{name: otlp-http, port: 4318, targetPort: 4318}]
YAML
	# every up starts the collector afresh, as it installs the chart afresh: its files (an emptyDir) are this run's only,
	# so a check never reads an earlier run's records (and a new certificate is served)
	: "$cert"
	k -n "$OTEL_NS" rollout restart deploy/otel-collector >/dev/null
	rollout "$OTEL_NS" otel-collector
	ok "the collector receives OTLP at $OTEL_ENDPOINT"
}

# telemetry_profile: the cluster profile's items that point platform A's nodes at the collector. The destination is
# cluster-wide, one for the whole cluster (hugr-node spec 005), and the nodes trust its certificate through their CA
# bundle, at the path the operator mounts it at
telemetry_profile() {
	local key
	key="$(k -n hugr get hp -o jsonpath='{.items[0].spec.caBundle.configMapRef.key}')"
	[ -n "$key" ] || fail "the platform's CA bundle key"
	cat <<SQL
ACL ADMIN CLUSTER SET acl_otel_endpoint = '$OTEL_ENDPOINT';
ACL ADMIN CLUSTER SET acl_otel_protocol = 'http/protobuf';
ACL ADMIN CLUSTER SET acl_otel_certificate = '/etc/hugr/ca/$key';
-- every decision, allowed or refused, as a record (acl-otel's levels: off, denied, decisions, all)
ACL ADMIN CLUSTER SET acl_otel_level_rules = '[{"level": "decisions"}]';
ACL ADMIN CLUSTER SET acl_otel_metrics_interval = 10;
SQL
}

# otel_file <name>: one of the collector's files (logs.jsonl, metrics.jsonl, traces.jsonl), as it is now
otel_file() {
	k -n "$OTEL_NS" exec deploy/otel-collector -c reader -- cat "/data/$1" 2>/dev/null || true
}

# otel_logs: the log records the collector received, one JSON object per line - scope, severity, body, the record's
# attributes and its resource's
otel_logs() {
	otel_file logs.jsonl | python3 -c '
import json, sys
def value(v):
    for k in ("stringValue", "intValue", "doubleValue", "boolValue"):
        if k in v:
            return v[k]
    return None
def attrs(items):
    return {a["key"]: value(a.get("value", {})) for a in items or []}
for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    # the collector writes the file while it is read: its last line may be cut mid-record
    try:
        batch = json.loads(line)
    except ValueError:
        continue
    for rl in batch.get("resourceLogs", []):
        resource = attrs(rl.get("resource", {}).get("attributes"))
        for sl in rl.get("scopeLogs", []):
            scope = sl.get("scope", {}).get("name", "")
            for r in sl.get("logRecords", []):
                print(json.dumps({"scope": scope, "severity": r.get("severityText", ""),
                                  "body": r.get("body", {}).get("stringValue", ""), "trace": r.get("traceId", ""),
                                  "attrs": attrs(r.get("attributes")), "resource": resource}))'
}

# otel_metrics: the metric points the collector received, one JSON object per line - name, the point's attributes,
# its value and its resource's attributes
otel_metrics() {
	otel_file metrics.jsonl | python3 -c '
import json, sys
def value(v):
    for k in ("stringValue", "intValue", "doubleValue", "boolValue"):
        if k in v:
            return v[k]
    return None
def attrs(items):
    return {a["key"]: value(a.get("value", {})) for a in items or []}
for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    # the collector writes the file while it is read: its last line may be cut mid-record
    try:
        batch = json.loads(line)
    except ValueError:
        continue
    for rm in batch.get("resourceMetrics", []):
        resource = attrs(rm.get("resource", {}).get("attributes"))
        for sm in rm.get("scopeMetrics", []):
            for m in sm.get("metrics", []):
                for kind in ("sum", "gauge"):
                    for p in m.get(kind, {}).get("dataPoints", []):
                        v = p.get("asInt", p.get("asDouble"))
                        print(json.dumps({"name": m["name"], "attrs": attrs(p.get("attributes")),
                                          "value": float(v) if v is not None else None, "resource": resource}))'
}

# otel_has_log <python condition on r>: a received record satisfies it. The input is read whole before deciding: a
# reader that stops at the first match closes the pipe, and under pipefail the writer's broken pipe fails the check
otel_has_log() {
	otel_logs | python3 -c '
import json, sys
cond = sys.argv[1]
records = [json.loads(l) for l in sys.stdin.read().splitlines() if l.strip()]
sys.exit(0 if any(eval(cond, {}, {"r": r}) for r in records) else 1)' "$1"
}

# otel_metric_nodes <name>: how many nodes (service.instance.id) sent the metric
otel_metric_nodes() {
	otel_metrics | python3 -c '
import json, sys
name = sys.argv[1]
print(len({m["resource"].get("service.instance.id") for m in map(json.loads, filter(str.strip, sys.stdin)) if m["name"] == name}))' "$1"
}

# otel_metric_ok <name> <python condition on the last value per node, v>: every node that sent it holds
otel_metric_ok() {
	otel_metrics | python3 -c '
import json, sys
name, cond = sys.argv[1], sys.argv[2]
last = {}
for m in map(json.loads, filter(str.strip, sys.stdin)):
    if m["name"] == name:
        last[(m["resource"].get("service.instance.id"), json.dumps(m["attrs"], sort_keys=True))] = m["value"]
sys.exit(0 if last and all(eval(cond, {}, {"v": v}) for v in last.values()) else 1)' "$1" "$2"
}

# check_telemetry: the audit reaches the collector - a decision of each verdict as a log record, acl's counters and
# tresor's from the nodes of both groups as metrics, and acl-otel healthy and exporting without errors
check_telemetry() {
	step "the audit through OpenTelemetry (spec 018): decisions as logs, acl's and tresor's counters as metrics"
	local got g pod
	# the telemetry's items are of the restart class (a node's configuration is locked after its bootstrap): a node
	# started before the seed wrote them has no destination until it restarts - in a whole run the rollout checks have
	# rolled every group by now; after an up alone, a group whose nodes lack it rolls here
	for g in "${GROUPS_[@]}"; do
		for pod in $(pods "$g"); do
			if [ "$(as breakglass "$pod" "ACL NATIVE SELECT current_setting('acl_otel_endpoint')")" != "$OTEL_ENDPOINT" ]; then
				restart_group "$g"
				break
			fi
		done
	done
	got="$(via_front analyst-a "SELECT count(*) FROM orders")" || fail "analyst_a's read through the front: $got"
	# a session on a node of b too: its counters move only once one opens there
	got="$(via_front analyst-b "SELECT count(*) FROM orders")" || fail "analyst_b's read through the front: $got"
	if got="$(via_front analyst-a "DELETE FROM orders" 2>&1)"; then
		fail "analyst_a deleted from demo.orders: $got"
	fi
	eventually 90 "analyst_a's read as an allowed record" otel_has_log \
		'r["attrs"].get("acl.kind") == "statement" and r["attrs"].get("acl.verdict") == "allowed" and "analyst_a" in str(r["attrs"].get("acl.roles"))'
	eventually 90 "analyst_a's delete as a refused record" otel_has_log \
		'r["attrs"].get("acl.kind") == "statement" and r["attrs"].get("acl.verdict") == "denied" and "analyst_a" in str(r["attrs"].get("acl.roles")) and r["severity"] == "WARN"'
	ok "analyst_a's read and its refused delete reached the collector as records, the refusal at WARN"
	eventually 90 "acl.sessions.opened from the nodes of a and b" otel_metric_from acl.sessions.opened 2
	eventually 90 "acl-otel healthy on every node" otel_metric_ok acl_otel.healthy 'v == 1'
	# a counter that never moved may not be sent at all
	otel_metric_ok acl_otel.export_errors 'v == 0' || ! otel_metric_from acl_otel.export_errors 1 ||
		fail "acl-otel counted export errors"
	ok "acl's counters arrive from the nodes of a and b; acl-otel is healthy and exports without errors"
	eventually 90 "tresor's events counted" otel_metric_from tresor.events 1
	# spec 019: the IdP exchanges a session's token for every node, so no session goes without its delegation grant -
	# a refusal is one session_grant error record of tresor's per session (detail "failed"); a grant whose revocation
	# the service did not answer (detail "revoked", the grant ending with its ttl) was obtained
	# a native user (check_tds's alice) has the node's own ticket, not the IdP's token: there is nothing to exchange
	! otel_has_log 'r["scope"] == "tresor" and r["attrs"].get("tresor.kind") == "session_grant" and r["attrs"].get("tresor.outcome") == "error" and r["attrs"].get("tresor.detail") == "failed" and not str(r["attrs"].get("tresor.user")).startswith("subject:local|")' ||
		fail "tresor refused a session's delegation grant (a session_grant error reached the collector)"
	ok "tresor's events arrive as tresor.events, and no session went without its delegation grant"
}

# check_orchestrator_audit (spec 022): the orchestrator's own records reach the collector - a group changed in the
# console as group.change with the person and the change, the same group changed with kubectl as resource.change with
# the Kubernetes user, a console action's statement in acl's records under the console's trace, the autoscaler's
# decisions; its counters healthy, and status.telemetry says so
check_orchestrator_audit() {
	step "the orchestrator's audit (spec 022): its records and counters on the collector, linked to acl's by the trace"
	local trace orchestrator='r["resource"].get("service.name") == "hugr-orchestrator"'
	console_api admin PATCH groups/b '{"scaling": {"mode": "manual", "min": 1, "max": 3}}' >/dev/null ||
		fail "the console changed group b's bounds"
	eventually 60 "the console's change as group.change, with the person and the change" otel_has_log \
		"$orchestrator"' and r["attrs"].get("hugr.kind") == "group.change" and r["attrs"].get("hugr.actor") == "person" and "|" in str(r["attrs"].get("hugr.subject")) and "scaling.max" in str(r["attrs"].get("hugr.change")) and r["severity"] == "INFO"'
	k -n hugr patch hng b --type=merge -p '{"spec":{"scaling":{"max":4}}}' >/dev/null || fail "kubectl changed group b"
	eventually 60 "kubectl's change as resource.change, with the Kubernetes user" otel_has_log \
		"$orchestrator"' and r["attrs"].get("hugr.kind") == "resource.change" and r["attrs"].get("hugr.actor") == "kubernetes" and r["attrs"].get("hugr.resource") == "HugrNodeGroup/b" and r["attrs"].get("hugr.subject") not in (None, "", "system:serviceaccount:hugr:hugr-platform") and "scaling.max" in str(r["attrs"].get("hugr.change"))'
	k -n hugr patch hng b --type=merge -p '{"spec":{"scaling":null}}' >/dev/null || fail "group b's bounds back"
	ok "group b changed in the console arrived as group.change with the person, and with kubectl as resource.change with the Kubernetes user"

	# the console's answer names its trace; acl's record of the statement it ran for it (the person's rights, read
	# with a token the console has not seen) carries the same trace id
	CONSOLE_TRACE_FILE="$WORK/console.trace" console_api admin GET me >/dev/null || fail "the console's me"
	trace="$(cut -d- -f2 "$WORK/console.trace")"
	[[ "$trace" =~ ^[0-9a-f]{32}$ ]] || fail "the console's answer names no trace: $(cat "$WORK/console.trace")"
	eventually 90 "acl's record of the console's statement under its trace" otel_has_log \
		'r["resource"].get("service.name") != "hugr-orchestrator" and r["attrs"].get("acl.kind") == "statement" and r["trace"] == "'"$trace"'"'
	ok "acl's record of the console's statement carries the console action's trace $trace"

	# check 17's autoscaling, as the orchestrator recorded it
	otel_has_log "$orchestrator"' and r["attrs"].get("hugr.kind") == "autoscale" and r["attrs"].get("hugr.group") == "a"' ||
		fail "no autoscale record of group a"
	eventually 90 "the orchestrator's audit healthy" otel_metric_ok hugr.audit.healthy 'v == 1'
	# before a replica read its destination (its first seconds) a record has none: only a failed export or a full
	# queue is a loss
	orchestrator_lost || fail "the orchestrator lost records: $(k -n hugr get hp -o jsonpath='{.items[0].status.telemetry}')"
	eventually 60 "status.telemetry healthy" platform_telemetry_healthy
	ok "the autoscaler's decisions are records; the orchestrator's counters say healthy, no export failed, as status.telemetry does"
}

# check_front_telemetry (spec 035): the front's metrics and records reach the collector, and a statement a client traced
# has the front's spans, the client's children, and the node's record in the one trace
check_front_telemetry() {
	step "the front's telemetry (spec 035): its metrics, records and spans on the collector"
	local trace port code fronts pod front='r["resource"].get("service.name") == "hugr-front"'
	otel_has_log "$front"' and r["attrs"].get("hugr.kind") == "front.start"' || fail "no front told its start"
	# one to each front: the checks go through a forward to one pod, the other may have served no call yet - and a front
	# with no call has no such metric
	fronts="$(k -n hugr get pods -l app.kubernetes.io/name=hugr-front --field-selector status.phase=Running -o name)"
	[ "$(wc -l <<<"$fronts")" -ge 2 ] || fail "not two fronts: $fronts"
	for pod in $fronts; do
		port="$(forward hugr "$pod" 9494)" || fail "the quack port of $pod"
		code="$(curl -sS -m 20 --cacert "$WORK/ca.crt" --connect-to "hugr-front.hugr.svc:9494:127.0.0.1:$port" -o /dev/null \
			-w '%{http_code}' --data-binary 'not a quack message' https://hugr-front.hugr.svc:9494/quack)" || true
		[ "$code" = 400 ] || fail "a body that is no quack message got $code from $pod"
	done
	eventually 60 "the refused message as a record" otel_has_log \
		"$front"' and r["attrs"].get("hugr.kind") == "front.call" and r["attrs"].get("hugr.reason_code") == "refused" and r["severity"] == "WARN"'
	trace="$(python3 -c 'import secrets; print(secrets.token_hex(16))')"
	via_front analyst-a "SELECT count(*) FROM orders" "-traceparent=00-$trace-00f067aa0ba902b7-01" >/dev/null ||
		fail "analyst_a's traced read through the front"
	eventually 60 "the front's spans in the client's trace" front_spans "$trace" 00f067aa0ba902b7
	eventually 90 "the node's record in the client's trace" otel_has_log \
		'"acl.kind" in r["attrs"] and r["attrs"]["acl.kind"] == "statement" and r["trace"] == "'"$trace"'"'
	eventually 90 "the fronts' export healthy" otel_metric_ok hugr.front.telemetry.healthy 'v == 1'
	eventually 90 "the calls of both fronts counted at the collector" otel_metric_from hugr.front.calls 2
	ok "the front's calls are counted at the collector, a refused one is a record, and a traced statement has the front and the node in the client's trace"
}

# front_spans <trace> <the client's span>: the front's spans of the trace, each the client's child
front_spans() {
	otel_file traces.jsonl | python3 -c '
import json, sys
names = set()
for line in filter(str.strip, sys.stdin):
    for rs in json.loads(line).get("resourceSpans", []):
        for ss in rs.get("scopeSpans", []):
            for s in ss.get("spans", []):
                if s["traceId"] == sys.argv[1] and s.get("parentSpanId") == sys.argv[2]:
                    names.add(s["name"])
sys.exit(0 if {"hugr.front flight GetFlightInfo", "hugr.front flight DoGet"} <= names else 1)' "$1" "$2"
}

# orchestrator_lost: no orchestrator replica counted a record dropped for a failed export or a full queue (the last
# value of each)
orchestrator_lost() {
	otel_metrics | python3 -c '
import json, sys
last = {}
for m in map(json.loads, filter(str.strip, sys.stdin)):
    if m["name"] == "hugr.audit.dropped" and m["attrs"].get("cause") in ("export failed", "queue full"):
        last[(m["resource"].get("service.instance.id"), m["attrs"]["cause"])] = m["value"]
sys.exit(0 if all(v == 0 for v in last.values()) else 1)'
}

# platform_telemetry_healthy: platform A's status.telemetry says the export is healthy
platform_telemetry_healthy() {
	[ "$(k -n hugr get hp -o jsonpath='{.items[0].status.telemetry.healthy}')" = true ]
}

# otel_metric_from <name> <n>: at least n nodes sent the metric
otel_metric_from() { [ "$(otel_metric_nodes "$1")" -ge "$2" ]; }
