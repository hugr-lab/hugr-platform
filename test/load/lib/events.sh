# shellcheck shell=bash
# What happens to the platform while the load runs (spec 034), each written with its time into $WORK/load/events-*.log:
#   LOAD_EXPAND_AT  seconds into the load: the cluster and the group users are expanded, as an administrator does
#   LOAD_EVENTS_AT  seconds into the load: the events below, LOAD_EVENTS_GAP seconds apart
LOAD_EXPAND_AT="${LOAD_EXPAND_AT:-0}" # 0: not
LOAD_EXPAND_MAX="${LOAD_EXPAND_MAX:-4}"
LOAD_EXPAND_VMS="${LOAD_EXPAND_VMS:-5}"
LOAD_EVENTS_AT="${LOAD_EVENTS_AT:-0}"
LOAD_EVENTS_GAP="${LOAD_EVENTS_GAP:-300}"
LOAD_EVENTS="${LOAD_EVENTS:-restart drain tresor kill}"

event() { printf '%s %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*"; }

# node_timeline <pod>: when it was asked for, got a VM, started and served
node_timeline() {
	k -n hugr get pod "$1" -o json | python3 -c '
import json, sys
p = json.load(sys.stdin)
at = {c["type"]: c["lastTransitionTime"] for c in p["status"].get("conditions", []) if c["status"] == "True"}
started = [c["state"].get("running", {}).get("startedAt", "-") for c in p["status"].get("containerStatuses", [])]
print("  %s on %s: asked %s, a VM %s, started %s, ready %s" % (p["metadata"]["name"], p["spec"].get("nodeName", "-"),
      p["metadata"]["creationTimestamp"], at.get("PodScheduled", "-"), ",".join(started) or "-", at.get("Ready", "-")))'
}

# group_restart <group>: as the console's button does - the Deployment is the operator's only
group_restart() {
	k -n hugr patch hng "$1" --type merge -p "{\"spec\":{\"restartedAt\":\"$(date -u +%Y-%m-%dT%H:%M:%SZ)\"}}" >/dev/null
}

# serving: the pods of group users the operator has serving, one a line
serving() {
	k -n hugr get pods -l platform.hugr.io/group=users -o json | python3 -c '
import json, sys
for p in json.load(sys.stdin)["items"]:
    if not p["metadata"].get("deletionTimestamp") and any(
            c["type"] == "Ready" and c["status"] == "True" for c in p["status"].get("conditions", [])):
        print(p["metadata"]["name"])'
}

# expand: more machines, then a larger group, then the resource group's larger limits - nobody is stopped
expand() {
	local before now pod deadline
	before="$(serving | sort)"
	event "expansion: users serves $(wc -l <<<"$before" | tr -d ' ') node(s)"
	if [ "$PROVIDER/$LOAD_SIZE" = aks/full ]; then
		pool_grow "$LOAD_EXPAND_VMS"
		event "expansion: Azure may grow the pool nodes to $LOAD_EXPAND_VMS VMs"
	fi
	k -n hugr patch hugrplatform hugr --type merge -p "{\"spec\":{\"plan\":{\"maxNodes\":$((12 + LOAD_EXPAND_MAX))}}}" >/dev/null &&
		k -n hugr patch hng users --type merge -p "{\"spec\":{\"scaling\":{\"max\":$LOAD_EXPAND_MAX}}}" >/dev/null || {
		event "FAILED: the group users' max"
		return 1
	}
	event "expansion: users may have $LOAD_EXPAND_MAX nodes"
	as load-admin "$(head -1 <<<"$before")" \
		"ALTER RESOURCE GROUP users SET (max_sessions 800)" >/dev/null || event "FAILED: the resource group's limits"
	event "expansion: the resource group users takes 800 sessions"
	deadline=$((SECONDS + 900))
	while [ "$SECONDS" -lt "$deadline" ]; do
		now="$(serving | sort)"
		for pod in $(comm -13 <(echo "$before") <(echo "$now")); do
			event "expansion: a new node serves"
			node_timeline "$pod"
		done
		before="$(sort -u <<<"$before"$'\n'"$now")"
		[ "$(wc -l <<<"$now" | tr -d ' ')" -lt "$LOAD_EXPAND_MAX" ] || break
		sleep 5
	done
	event "expansion: users serves $(serving | wc -l | tr -d ' ') nodes"
}

event_run() {
	local pod
	case "$1" in
	restart)
		event "event: a rolling restart of users"
		group_restart users || event "FAILED: the restart of users"
		;;
	drain)
		pod="$(serving | head -1)"
		event "event: $pod is drained (its pod deleted, with its grace)"
		k -n hugr delete pod "$pod" --wait=false >/dev/null
		;;
	tresor)
		event "event: tresor-server's replicas restart, one after another"
		k -n "$TRESOR_NS" rollout restart deploy/tresor >/dev/null
		;;
	kill)
		pod="$(serving | head -1)"
		event "event: $pod is killed, with no grace - its sessions break, and only they may"
		k -n hugr delete pod "$pod" --force --grace-period=0 >/dev/null 2>&1
		;;
	*) event "FAILED: no event $1" ;;
	esac
}

# events_start <the log>: what this load has planned, in the background; its pids in EVENT_PIDS
events_start() {
	EVENT_PIDS=""
	: >"$1"
	if [ "$LOAD_EXPAND_AT" != 0 ]; then
		(sleep "$LOAD_EXPAND_AT" && expand) >>"$1" 2>&1 &
		EVENT_PIDS="$EVENT_PIDS $!"
	fi
	if [ "$LOAD_EVENTS_AT" != 0 ]; then
		(
			sleep "$LOAD_EVENTS_AT"
			for e in $LOAD_EVENTS; do
				event_run "$e"
				sleep "$LOAD_EVENTS_GAP"
			done
		) >>"$1" 2>&1 &
		EVENT_PIDS="$EVENT_PIDS $!"
	fi
}
events_stop() { for p in ${EVENT_PIDS:-}; do kill "$p" 2>/dev/null || true; done; }
