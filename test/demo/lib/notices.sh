#!/usr/bin/env bash
# The demo's check of the policy-write notices (spec 023, hugr-node spec 057, duckdb-acl spec 213's stage 3).

# otel_metric_any <name> <python condition on the point m>: a point the collector received satisfies it
otel_metric_any() {
	otel_metrics | python3 -c '
import json, sys
name, cond = sys.argv[1], sys.argv[2]
points = [m for m in map(json.loads, filter(str.strip, sys.stdin.read().splitlines())) if m["name"] == name]
sys.exit(0 if any(eval(cond, {}, {"m": m}) for m in points) else 1)' "$1" "$2"
}

# check_policy_notices: a grant written on a node of group a reaches a node of group b that already serves the old one.
# The nodes run with acl's poll off, and node b has the grant in its cache (analyst_b read through it first), so it is
# the orchestrator's notice that makes b read the change; the orchestrator counts the notices it was reported and
# relayed, the writer its write
check_policy_notices() {
	step "policy-write notices (spec 023): a grant written on a node of a reaches a node of b through the orchestrator"
	local a b pod start
	a="$(first_pod a)" b="$(first_pod b)"
	for pod in "$a" "$b"; do
		[ "$(as breakglass "$pod" "ACL NATIVE SELECT current_setting('acl_policy_notices')")" = true ] ||
			fail "node $pod polls the policy store (acl_policy_notices is not on)"
	done
	[ "$(as analyst-b "$b" "SELECT count(*) FROM orders")" = 3 ] || fail "analyst_b on node $b before the grant"
	as admin "$a" "GRANT OBJECT demo.orders TO ROLE analyst_b RLS (region = 'north')" >/dev/null ||
		fail "analyst_b's object grant written on node $a"
	start=$(date +%s)
	eventually 30 "analyst_b on node $b reads 2 rows under the filter" reads analyst-b "$b" "SELECT count(*) FROM orders" 2
	ok "a row filter written on node $a reached node $b in $(($(date +%s) - start))s (each read a new client's session), the poll off"
	as admin "$a" "REVOKE OBJECT demo.orders FROM ROLE analyst_b" >/dev/null || fail "analyst_b's object grant revoked"
	eventually 30 "analyst_b on node $b reads the 3 rows again" reads analyst-b "$b" "SELECT count(*) FROM orders" 3
	ok "revoked on node $a: analyst_b reads demo.orders whole again on node $b"

	local orchestrator='m["resource"].get("service.name") == "hugr-orchestrator"'
	eventually 90 "the orchestrator counted reported notices" otel_metric_any hugr.policy.notices \
		"$orchestrator"' and m["attrs"].get("direction") == "reported" and m["value"] >= 1'
	eventually 90 "the orchestrator counted relayed notices" otel_metric_any hugr.policy.notices \
		"$orchestrator"' and m["attrs"].get("direction") == "relayed" and m["value"] >= 1'
	eventually 90 "the writer counted its policy writes" otel_metric_any acl.policy.writes 'm["value"] >= 1'
	ok "the orchestrator counted the notices reported and relayed (hugr.policy.notices), the nodes their writes (acl.policy.writes)"
}
