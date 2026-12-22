# shellcheck shell=bash
# The load test's node groups (spec 020): users (the people, auto 1..3) and etl (the ETL service account, auto 0..2 -
# at zero until its first statement, back to zero once idle). Each is group a's spec as the chart made it - its
# platform, size and doors' certificate - with its own identity (the realm has it: HUGR_DEMO_EXTRA_GROUPS) and
# scaling. The plan counts an auto group at its max: it is raised to hold them.
LOAD_USERS_MAX="${LOAD_USERS_MAX:-3}"
LOAD_ETL_MAX="${LOAD_ETL_MAX:-2}"
LOAD_IDLE="${LOAD_IDLE:-3m}"

install_groups() {
	step "the groups users (auto 1..$LOAD_USERS_MAX) and etl (auto 0..$LOAD_ETL_MAX, idle $LOAD_IDLE)"
	local plan
	plan="$(k -n hugr get hugrplatform hugr -o jsonpath='{.spec.plan.maxNodes}')"
	[ "${plan:-0}" -ge 12 ] || k -n hugr patch hugrplatform hugr --type merge -p '{"spec":{"plan":{"maxNodes":12}}}' >/dev/null ||
		fail "the plan's maxNodes"
	install_size
	local g min max
	# a node takes the collector's address at its start: the groups older than the profile's items report from here on
	for g in a b; do group_restart "$g" || fail "the restart of group $g"; done
	for g in users etl; do
		min=1 max="$LOAD_USERS_MAX"
		[ "$g" = users ] || min=0 max="$LOAD_ETL_MAX"
		k -n hugr get hng a -o json | python3 -c '
import json, sys
g, min_, max_, idle, client, size = sys.argv[1], int(sys.argv[2]), int(sys.argv[3]), *sys.argv[4:7]
a = json.load(sys.stdin)
spec = a["spec"]
spec["replicas"] = min_  # the autoscaler writes it from here on
spec["size"] = size
spec["identity"] = {"clientID": client}
spec["scaling"] = {"mode": "auto", "min": min_, "max": max_, "idle": idle, "cooldown": "30s",
                   "scaleDown": {"for": "1m"}}
# spec 020 stage 2: both groups serve quack too - the front routes the quack clients (the readers on users, the dbt
# ETL on etl) to them; a group without the door answers a quack client 503 through the front
spec["doors"] = dict(spec.get("doors") or {}, quack=True)
if g == "users":
    # the people: a node is added when 30 % of its 60 sessions (acl_max_sessions, the profile''s for users) live for
    # 30 s - the load''s readers hold about 22 - and one goes only when the group''s load fits in one node fewer at 25 %:
    # no step back while the load lasts, one once its sessions close
    spec["scaling"]["scaleUp"] = {"sessionsUsed": 30, "for": "30s"}
    # a surplus node with no session goes after 2 minutes (its default is 15)
    spec["scaling"]["scaleDown"] = {"for": "1m", "load": 25, "idle": "2m"}
print(json.dumps({"apiVersion": a["apiVersion"], "kind": a["kind"],
                  "metadata": {"name": g, "namespace": "hugr", "labels": {"hugr.demo/load": "true"}}, "spec": spec}))
' "$g" "$min" "$max" "$LOAD_IDLE" "$(group_client_id "$g")" "$(load_node_size)" | k apply -f - >/dev/null || fail "the group $g"
	done
	eventually 120 "the operator makes group users' Deployment" k -n hugr get deploy/hugr-node-users
	k -n hugr rollout status deploy/hugr-node-users --timeout 600s >/dev/null 2>&1 || {
		k -n hugr logs -l platform.hugr.io/group=users --tail 60 --prefix 2>&1 | redact >&2 || true
		fail "group users' nodes are not ready"
	}
	follow_logs
	ok "the groups: users serves $(pods users | wc -l | tr -d ' ') node(s); etl is at $(pods etl | wc -l | tr -d ' ')"
}
