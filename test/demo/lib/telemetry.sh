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
    for rl in json.loads(line).get("resourceLogs", []):
        resource = attrs(rl.get("resource", {}).get("attributes"))
        for sl in rl.get("scopeLogs", []):
            scope = sl.get("scope", {}).get("name", "")
            for r in sl.get("logRecords", []):
                print(json.dumps({"scope": scope, "severity": r.get("severityText", ""),
                                  "body": r.get("body", {}).get("stringValue", ""),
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
    for rm in json.loads(line).get("resourceMetrics", []):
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
	! otel_has_log 'r["scope"] == "tresor" and r["attrs"].get("tresor.kind") == "session_grant" and r["attrs"].get("tresor.outcome") == "error" and r["attrs"].get("tresor.detail") == "failed"' ||
		fail "tresor refused a session's delegation grant (a session_grant error reached the collector)"
	ok "tresor's events arrive as tresor.events, and no session went without its delegation grant"
}

# otel_metric_from <name> <n>: at least n nodes sent the metric
otel_metric_from() { [ "$(otel_metric_nodes "$1")" -ge "$2" ]; }
