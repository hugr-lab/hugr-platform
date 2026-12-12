#!/usr/bin/env bash
# The demo's check of the policy-write notices (spec 023, hugr-node spec 057, duckdb-acl spec 213's stage 3).

# role_seen <pod> <role>: the node lists the role
role_seen() { [ "$(as admin "$1" "SELECT count(*) FROM platform.roles WHERE role = '$2'" 2>/dev/null)" = 1 ]; }
role_gone() { [ "$(as admin "$1" "SELECT count(*) FROM platform.roles WHERE role = '$2'" 2>/dev/null)" = 0 ]; }

# otel_metric_any <name> <python condition on the point m>: a point the collector received satisfies it
otel_metric_any() {
	otel_metrics | python3 -c '
import json, sys
name, cond = sys.argv[1], sys.argv[2]
points = [m for m in map(json.loads, filter(str.strip, sys.stdin.read().splitlines())) if m["name"] == name]
sys.exit(0 if any(eval(cond, {}, {"m": m}) for m in points) else 1)' "$1" "$2"
}

# check_policy_notices: a role made on a node of group a is listed on a node of group b at its next statement. The
# nodes run with acl's poll off, so it is the orchestrator's notice that told b; the orchestrator counts the notices
# it was reported and relayed, and the writer counts its write
check_policy_notices() {
	step "policy-write notices (spec 023): a write on a node of a reaches a node of b through the orchestrator"
	local a b pod role start took
	a="$(first_pod a)" b="$(first_pod b)"
	for pod in "$a" "$b"; do
		[ "$(as breakglass "$pod" "ACL NATIVE SELECT current_setting('acl_policy_notices')")" = true ] ||
			fail "node $pod polls the policy store (acl_policy_notices is not on)"
	done
	role="notice_probe_$(date +%s)"
	role_seen "$b" "$role" && fail "node $b lists $role before it was made"
	as admin "$a" "CREATE ROLE $role" >/dev/null || fail "CREATE ROLE $role on node $a"
	start=$(date +%s)
	eventually 30 "node $b lists $role" role_seen "$b" "$role"
	took=$(($(date +%s) - start))
	ok "a role made on node $a was listed on node $b ${took}s later (each check is a new client's session), the poll off"
	as admin "$a" "DROP ROLE $role" >/dev/null || fail "DROP ROLE $role on node $a"
	eventually 30 "node $b no longer lists $role" role_gone "$b" "$role"

	local orchestrator='m["resource"].get("service.name") == "hugr-orchestrator"'
	eventually 90 "the orchestrator counted reported notices" otel_metric_any hugr.policy.notices \
		"$orchestrator"' and m["attrs"].get("direction") == "reported" and m["value"] >= 1'
	eventually 90 "the orchestrator counted relayed notices" otel_metric_any hugr.policy.notices \
		"$orchestrator"' and m["attrs"].get("direction") == "relayed" and m["value"] >= 1'
	eventually 90 "the writer counted its policy writes" otel_metric_any acl.policy.writes 'm["value"] >= 1'
	ok "the orchestrator counted the notices reported and relayed (hugr.policy.notices), the nodes their writes (acl.policy.writes)"
}
