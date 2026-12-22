# shellcheck shell=bash
# The load's stand on AKS (spec 034): its size, its pools of VMs and where its telemetry can be looked at.
#   LOAD_SIZE=small   three VMs for everything (12 vCPU): where the run itself is worked out; its numbers are not kept
#   LOAD_SIZE=full    a VM for the platform (the demo's own pool), a pool for the sources and the clients, a pool for the
#                     nodes that grows under the load (pool_grow)
LOAD_SIZE="${LOAD_SIZE:-small}"
export HUGR_AKS_LOCATION="${HUGR_AKS_LOCATION:-germanywestcentral}" # where the subscription has its quota
LOAD_POOL_VMS="${LOAD_POOL_VMS:-2}"   # the sources, the clients, the collector
NODES_POOL_VMS="${NODES_POOL_VMS:-2}" # the hugr-node pods, one a VM
NODES_POOL_VM="${NODES_POOL_VM:-Standard_D4ds_v6}" # with a local NVMe disk, for the spill
TELEMETRY_RG=hugr-platform-load-telemetry
TELEMETRY_CAP_GB="${TELEMETRY_CAP_GB:-5}" # a day's ingestion, at most
# where a pod of the sources or the clients runs: the lines of its spec (empty where everything shares the VMs)
LOAD_PLACEMENT=""
case "$PROVIDER/$LOAD_SIZE" in
aks/small) export HUGR_AKS_NODES="${HUGR_AKS_NODES:-3}" ;;
aks/full)
	export HUGR_AKS_NODES="${HUGR_AKS_NODES:-1}"
	LOAD_PLACEMENT='      nodeSelector: {hugr-load: load}
      tolerations: [{key: hugr-load, operator: Exists}]
'
	;;
minikube/*) ;;
*) fail "LOAD_SIZE is small or full, not $LOAD_SIZE" ;;
esac

# placed: the manifests on stdin, LOAD_PLACEMENT's lines in each pod template's spec
placed() {
	python3 -c 'import re, sys
sys.stdout.write(re.sub(r"(?m)^    spec:\n", lambda m: m.group(0) + sys.argv[1], sys.stdin.read()))' "$LOAD_PLACEMENT"
}

pool_add() { # <name> <count> <VM size> [arguments]: a pool of VMs only the pods that name it run on
	[ -z "$(azs aks nodepool show -g "$AKS_RG" --cluster-name "$AKS_CLUSTER" -n "$1" --query name -o tsv 2>/dev/null)" ] || return 0
	azs aks nodepool add -g "$AKS_RG" --cluster-name "$AKS_CLUSTER" -n "$1" --node-count "$2" --mode User \
		--node-vm-size "$3" --labels hugr-load="$1" --node-taints "hugr-load=$1:NoSchedule" "${@:4}" \
		-o none || fail "the pool $1 of $2 VMs"
}
install_pools() {
	[ "$PROVIDER/$LOAD_SIZE" = aks/full ] || return 0
	step "the pools of VMs: load ($LOAD_POOL_VMS), nodes ($NODES_POOL_VMS)"
	# one at a time: AKS takes one operation on a cluster
	pool_add load "$LOAD_POOL_VMS" "${HUGR_AKS_VM:-Standard_D4s_v6}"
	# the nodes spill to their VM's own NVMe disk (220 GiB on a D4ds_v6): with an ephemeral OS disk the kubelet's
	# directory, and so a pod's emptyDir, is on it. A size without a `d` has the network's OS disk only
	pool_add nodes "$NODES_POOL_VMS" "$NODES_POOL_VM" --node-osdisk-type Ephemeral --node-osdisk-size 200
	ok "the pools load and nodes"
}
# pool_grow <max>: Azure may add VMs to the nodes' pool up to max, and takes the empty ones away
pool_grow() {
	azs aks nodepool update -g "$AKS_RG" --cluster-name "$AKS_CLUSTER" -n nodes --enable-cluster-autoscaler \
		--min-count "$NODES_POOL_VMS" --max-count "$1" -o none || fail "the pool nodes up to $1 VMs"
}

# install_size: the size `load` of a node - at least 8 GiB: the attached catalogs, the policy and the files' cache are kept
# in its memory beside the statements. On the full stand a VM of its own (4 vCPU, 16 GiB less what AKS keeps)
load_node_size() { if [ "$PROVIDER" = aks ]; then echo load; else echo small; fi; }
install_size() {
	[ "$(load_node_size)" = load ] || return 0
	k -n hugr get hugrplatform hugr -o json | python3 -c '
import json, sys
full = sys.argv[1] == "full"
spec = json.load(sys.stdin)["spec"]
sizes, plan = spec["sizes"], spec["plan"]
sizes["load"] = {"resources": {"requests": {"cpu": "3", "memory": "11Gi"}, "limits": {"memory": "11Gi"}}, "threads": 4,
                 "temp": {"medium": "local", "size": "120Gi"},
                 "scheduling": {"nodeSelector": {"hugr-load": "nodes"},
                                "tolerations": [{"key": "hugr-load", "operator": "Exists"}]}}
if not full:  # beside everything else: it may take 8 GiB, a VM must have 4 of them free
    sizes["load"] = {"resources": {"requests": {"cpu": "1", "memory": "4Gi"}, "limits": {"memory": "8Gi"}}, "threads": 4,
                     "temp": {"medium": "local", "size": "20Gi"}}
plan["sizes"] = sorted(set(plan.get("sizes", [])) | {"load"})
print(json.dumps({"spec": {"sizes": sizes, "plan": plan}}))' "$LOAD_SIZE" >"$WORK/load-size.json" &&
		k -n hugr patch hugrplatform hugr --type merge --patch-file "$WORK/load-size.json" >/dev/null ||
		fail "the size load"
}

# check_spill_disk: a pod's emptyDir on the nodes' pool is on the VM's NVMe disk, and how fast it is written and read there
# past the page cache - what a node spills to
check_spill_disk() {
	[ "$PROVIDER/$LOAD_SIZE" = aks/full ] || return 0
	step "the nodes' spill disk: the VM's own NVMe"
	namespace load
	mkdir -p "$WORK/load"
	k -n load delete pod spill-disk --ignore-not-found >/dev/null
	k apply -f - >/dev/null <<'YAML' || fail "the pod spill-disk"
apiVersion: v1
kind: Pod
metadata: {name: spill-disk, namespace: load}
spec:
  restartPolicy: Never
  nodeSelector: {hugr-load: nodes}
  tolerations: [{key: hugr-load, operator: Exists}]
  containers:
    - name: disk
      image: debian:stable-slim
      resources: {requests: {cpu: 100m, memory: 64Mi}}
      command: [bash, -c]
      args:
        - |
          # a v6 VM has its network disks on NVMe too: the disk's model says which it is
          d=$(readlink -f "/sys/dev/block/$(awk '$5 == "/spill" {print $3}' /proc/self/mountinfo)")
          while [ "$d" != / ] && [ ! -f "$d/device/model" ]; do d=$(dirname "$d"); done
          echo "model $(cat "$d/device/model")"
          dd if=/dev/zero of=/spill/f bs=1M count=4096 oflag=direct 2>&1 | tail -1 | sed 's/^/write /'
          dd if=/spill/f of=/dev/null bs=1M iflag=direct 2>&1 | tail -1 | sed 's/^/read /'
      volumeMounts: [{name: spill, mountPath: /spill}]
  volumes: [{name: spill, emptyDir: {sizeLimit: 8Gi}}]
YAML
	eventually 180 "the disk's measure" pod_done load spill-disk
	k -n load logs spill-disk | tee "$WORK/load/spill-disk.log"
	k -n load delete pod spill-disk --wait=false >/dev/null
	grep -q '^model Microsoft NVMe Direct Disk' "$WORK/load/spill-disk.log" || fail "a node's spill is not on the VM's own disk"
	ok "a node spills to the VM's NVMe disk"
}
pod_done() { [ "$(k -n "$1" get pod "$2" -o jsonpath='{.status.phase}')" = Succeeded ]; }

# install_telemetry: Application Insights over a Log Analytics workspace, in a group of its own - it outlives the stand until
# telemetry_down - and the run's collector sending there too, beside its files. The connection string is an ingestion
# key: it writes telemetry and reads nothing; it lives in the run's state and one Secret, and ends with the group.
install_telemetry() {
	[ "$PROVIDER" = aks ] || return 0
	step "Application Insights in $TELEMETRY_RG (at most $TELEMETRY_CAP_GB GB a day), the collector sending there"
	local tags ws
	tags="purpose=hugr-platform-load"
	if [ "$(azs group exists -n "$TELEMETRY_RG")" = true ]; then
		[ "$(azs group show -n "$TELEMETRY_RG" --query tags.purpose -o tsv)" = hugr-platform-load ] ||
			fail "the group $TELEMETRY_RG is not the load's (its purpose tag): nothing is done to it"
	else
		azs group create -n "$TELEMETRY_RG" -l "$AKS_LOCATION" --tags "$tags" -o none || fail "the group $TELEMETRY_RG"
	fi
	ws="$(azs monitor log-analytics workspace create -g "$TELEMETRY_RG" -n hugr-load --quota "$TELEMETRY_CAP_GB" \
		--retention-time 30 --query id -o tsv)" && [ -n "$ws" ] || fail "the workspace hugr-load"
	azs monitor app-insights component show -g "$TELEMETRY_RG" --app hugr-load -o none 2>/dev/null ||
		azs monitor app-insights component create -g "$TELEMETRY_RG" --app hugr-load -l "$AKS_LOCATION" --workspace "$ws" \
			-o none || fail "Application Insights hugr-load"
	(umask 077 && azs monitor app-insights component show -g "$TELEMETRY_RG" --app hugr-load \
		--query connectionString -o tsv | tr -d '\n' >"$WORK/secrets/insights")
	[ -s "$WORK/secrets/insights" ] || fail "Application Insights' connection string"
	mask "$WORK/secrets/insights"
	k -n "$OTEL_NS" delete secret insights --ignore-not-found >/dev/null
	k -n "$OTEL_NS" create secret generic insights --from-file=connection="$WORK/secrets/insights" >/dev/null ||
		fail "the collector's Secret"
	k -n "$OTEL_NS" get configmap otel-collector -o json | insights_config >"$WORK/otel-collector.json" &&
		k -n "$OTEL_NS" patch configmap otel-collector --type merge --patch-file "$WORK/otel-collector.json" >/dev/null ||
		fail "the collector's configuration"
	k -n "$OTEL_NS" patch deploy otel-collector -p '{"spec": {"template": {"spec": {"containers": [{"name": "collector",
		"env": [{"name": "INSIGHTS", "valueFrom": {"secretKeyRef": {"name": "insights", "key": "connection"}}}]}]}}}}' \
		>/dev/null || fail "the collector's environment"
	k -n "$OTEL_NS" rollout restart deploy/otel-collector >/dev/null
	rollout "$OTEL_NS" otel-collector
	workbook
	ok "the collector sends to Application Insights hugr-load, whose workbook is \"hugr-platform load\""
}
# workbook: the run at a glance, over the workspace's tables - its queries are test/load/workbook.kql
workbook() {
	local app
	app="$(azs monitor app-insights component show -g "$TELEMETRY_RG" --app hugr-load --query id -o tsv)"
	python3 - "$LOAD/workbook.kql" "$app" "$AKS_LOCATION" >"$WORK/workbook.json" <<'PY' || fail "the workbook"
import json, re, sys
text, app, location = open(sys.argv[1]).read(), sys.argv[2], sys.argv[3]
items = [{"type": 9, "name": "time", "content": {"version": "KqlParameterItem/1.0", "style": "pills", "parameters": [
    {"version": "KqlParameterItem/1.0", "name": "range", "label": "Time", "type": 4, "isRequired": True,
     "value": {"durationMs": 14400000}, "typeSettings": {"allowCustom": True, "selectableValues": [
         {"durationMs": h * 3600000} for h in (1, 4, 12, 24, 72)]}}]}}]
# "// title | visualization" and the query under it, up to the next title
for title, kind, query in re.findall(r"(?m)^// (.+?) \| (\w+)\n((?:(?!//).*\n?)+)", text):
    items.append({"type": 3, "name": title, "customWidth": "50", "content": {
        "version": "KqlItem/1.0", "query": query.strip(), "size": 0, "title": title, "queryType": 0,
        "timeContextFromParameter": "range", "resourceType": "microsoft.insights/components", "visualization": kind}})
assert len(items) > 5
print(json.dumps({"location": location, "kind": "shared", "properties": {
    "displayName": "hugr-platform load", "category": "workbook", "sourceId": app, "version": "Notebook/1.0",
    "serializedData": json.dumps({"version": "Notebook/1.0", "items": items, "fallbackResourceIds": [app]})}}))
PY
	# one workbook however often the step runs: its name is made of the component's
	azs rest --method PUT --headers Content-Type=application/json --body "@$WORK/workbook.json" -o none --url \
		"https://management.azure.com/subscriptions/$SUBSCRIPTION/resourceGroups/$TELEMETRY_RG/providers/Microsoft.Insights/workbooks/$(python3 -c 'import sys, uuid; print(uuid.uuid5(uuid.NAMESPACE_URL, sys.argv[1]))' "$app")?api-version=2022-04-01" ||
		fail "the workbook"
}
# insights_config: the collector's ConfigMap on stdin (JSON), the patch that adds Application Insights to every pipeline
insights_config() {
	python3 -c '
import json, sys
text = json.load(sys.stdin)["data"]["config.yaml"]
if "azuremonitor:" not in text:
    a, b = "exporters:\n", "[file/"
    assert text.count(a) == 1 and text.count(b) == 3, "the collector configuration is not the one this edits"
    text = text.replace(a, a + "  azuremonitor:\n    connection_string: ${env:INSIGHTS}\n"
                        "    sending_queue: {enabled: true, queue_size: 5000}\n", 1)
    text = text.replace(b, "[azuremonitor, file/")
print(json.dumps({"data": {"config.yaml": text}}))'
}
# telemetry_down: the group with everything the runs sent, deleted (when they were looked into)
telemetry_down() {
	step "Azure: deleting $TELEMETRY_RG - every run's telemetry"
	SUBSCRIPTION="${SUBSCRIPTION:-$(az account show --query id -o tsv)}" # the stand is gone, and its state with it
	[ "$(azs group exists -n "$TELEMETRY_RG")" = true ] || {
		ok "no $TELEMETRY_RG"
		return 0
	}
	[ "$(azs group show -n "$TELEMETRY_RG" --query tags.purpose -o tsv)" = hugr-platform-load ] ||
		fail "the group $TELEMETRY_RG is not the load's (its purpose tag): left alone"
	azs group delete -n "$TELEMETRY_RG" --yes -o none || fail "deleting $TELEMETRY_RG"
	ok "deleted"
}
load_leftovers() {
	provider_leftovers
	echo "the load's telemetry (test/load/run.sh aks telemetry-down):"
	az group list --tag purpose=hugr-platform-load --query '[].name' -o tsv
}
