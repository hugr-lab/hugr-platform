#!/usr/bin/env bash
# The demo's checks of spec 025: a user context script written and dropped from the console (duckdb-acl spec 212), and
# a source's caches reset on every node from it (duckdb-acl spec 214).

# check_user_context_scripts: group a's user context script written from the console's User context tab - read back
# with its policy, its statement acl's grammar - then dropped; the session script beside it is untouched. The demo has
# no function granted AS USER, so no call runs it here: acl's own suite runs a call's scripts.
check_user_context_scripts() {
	step "user context scripts from the console (spec 025): written, read back, dropped"
	local out form="{\"group\": \"a\", \"role\": \"\", \"kind\": \"call\", \"sql\": \"SET VARIABLE demo_call = 'a'\", \"onError\": \"continue\"}"
	out="$(ss_read 'group=a&kind=call')" || fail "group a's user context script"
	json_true "$out" "not r['exists']" || fail "group a has a user context script before the check: $out"
	out="$(console_api admin POST policy/session-script/preview "$(json_body '{"form": json.loads(a[0]), "version": ""}' "$form")")" ||
		fail "the user context script's statement"
	json_true "$out" "r['statements'] == [a[0]]" "ALTER RESOURCE GROUP \"a\" SET USER CONTEXT SCRIPT 'SET VARIABLE demo_call = ''a''' ON ERROR CONTINUE" ||
		fail "the user context script's statement: $out"
	ss_change "$form" || fail "group a's user context script written"
	out="$(ss_read 'group=a&kind=call')" || fail "group a's user context script read back"
	json_true "$out" "r['exists'] and r['sql'] == \"SET VARIABLE demo_call = 'a'\" and r['onError'] == 'continue'" ||
		fail "group a's user context script read back: $out"
	out="$(ss_read 'group=a')" || fail "group a's session script"
	json_true "$out" "r['sql'] != \"SET VARIABLE demo_call = 'a'\"" || fail "the user context script was written as the session script: $out"
	ok "group a's user context script written as shown (ALTER RESOURCE GROUP \"a\" SET USER CONTEXT SCRIPT … ON ERROR CONTINUE) and read back; its session script untouched"
	ss_drop '{"group": "a", "role": "", "kind": "call"}' || fail "group a's user context script dropped"
	out="$(ss_read 'group=a&kind=call')" || fail "group a's user context script after the drop"
	json_true "$out" "not r['exists']" || fail "group a's user context script after the drop: $out"
	if console_api admin POST policy/session-script/try "$(json_body '{"form": json.loads(a[0]), "session": {"role": "", "group": "a"}}' "$form")" >/dev/null 2>&1; then
		fail "a user context script was tried"
	fi
	ok "dropped; a trial of a user context script is refused (a trial opens no call's scope)"
}

# check_source_refresh: the console refreshes the source sales on every node (the cluster bundle's). Every node that
# attaches it resets its cache - acl counts each reset (acl.source.cache_resets) - and the orchestrator records the
# refresh with the person. The demo's PostgreSQL source has the staleness check on (spec 024), so a table made behind
# acl would be listed anyway: the nodes' own count of the reset is the proof here, not a listing.
check_source_refresh() {
	step "a source's caches reset on every node from the console (spec 025, duckdb-acl spec 214)"
	local out orchestrator='r["resource"].get("service.name") == "hugr-orchestrator"'
	out="$(console_api admin POST policy/sources/sales/refresh '{}')" || fail "the refresh of sales"
	json_true "$out" "r['database'] == 'sales' and r['node']" || fail "the refresh of sales: $out"
	# a node applies the policy's next version at its next statement whose check is due: one on each group's node
	eventually 120 "both groups' nodes reset sales" nodes_reset sales
	eventually 90 "the orchestrator recorded the refresh" otel_has_log \
		"$orchestrator"' and r["attrs"].get("hugr.kind") == "source.refresh" and r["attrs"].get("hugr.actor") == "person" and r["attrs"].get("hugr.database") == "sales"'
	ok "sales refreshed from the console: written on $(json_get "$out" "r['node']"), reset by the nodes of both groups (acl.source.cache_resets), recorded as source.refresh with the person"
}

# source_resets_from <database> <n>: at least n nodes counted a reset of the database's cache
source_resets_from() {
	otel_metrics | python3 -c '
import json, sys
db, n = sys.argv[1], int(sys.argv[2])
nodes = {m["resource"].get("service.instance.id") for m in map(json.loads, filter(str.strip, sys.stdin.read().splitlines()))
         if m["name"] == "acl.source.cache_resets" and m["attrs"].get("database") == db and (m["value"] or 0) >= 1}
sys.exit(0 if len(nodes) >= n else 1)' "$1" "$2"
}

# nodes_reset <database>: a statement on a node of each group (a node applies the policy's version at its next one),
# then the nodes of both groups counted a reset of the database's cache
nodes_reset() {
	local g
	for g in a b; do
		as admin "$(first_pod "$g")" "SELECT 1" >/dev/null 2>&1 || true
	done
	source_resets_from "$1" 2
}

# cr_read <group>: the cache reset scripts as the console reads them on a node of the group
cr_read() { console_api admin GET "policy/source-cache-resets?group=$1"; }

# cr_edit <form json> <version>: the edit previewed, then written as shown
cr_edit() {
	local out statements
	out="$(console_api admin POST policy/source-cache-reset/preview "$(json_body '{"form": json.loads(a[0]), "version": a[1]}' "$1" "$2")")" || return 1
	statements="$(json_get "$out" "json.dumps(r['statements'])")"
	out="$(console_api admin POST policy/source-cache-reset "$(json_body '{"form": json.loads(a[0]), "version": a[1], "statements": json.loads(a[2])}' "$1" "$2" "$statements")")" || return 1
	json_true "$out" "not r.get('refused')"
}

# check_source_cache_resets (spec 025 part 2): the sales source's cache reset scripts read on a node of group a - its
# extension's defaults (PostgreSQL: the source level alone) - its TABLE level set from the console, read back as set,
# then back to its default. Written for the node that carries duckdb-acl spec 215 (its view
# platform.source_cache_resets); not in run_checks until the demo's node does.
check_source_cache_resets() {
	step "a source's cache reset scripts from the console (spec 025 part 2, duckdb-acl spec 215)"
	local out version script="SELECT count(*) FROM postgres_query(\${database}, 'SELECT 1', clear_catalog_cache := true)"
	out="$(cr_read a)" || fail "the cache reset scripts on a node of a"
	json_true "$out" "any(s['database'] == 'sales' and s['attached'] and s['type'] == 'postgres' and [l['origin'] for l in s['levels']] == ['default'] * 3 for s in r['sources'])" ||
		fail "sales at its defaults: $out"
	version="$(json_get "$out" "[s['version'] for s in r['sources'] if s['database'] == 'sales'][0]")"
	cr_edit "$(json_body '{"group": "a", "database": "sales", "level": "TABLE", "op": "set", "sql": a[0]}' "$script")" "$version" ||
		fail "sales's TABLE script written"
	out="$(cr_read a)" || fail "the cache reset scripts read back"
	json_true "$out" "any(s['database'] == 'sales' and s['levels'][0] == {'level': 'TABLE', 'sql': a[0], 'shown': True, 'origin': 'set'} for s in r['sources'])" "$script" ||
		fail "sales's TABLE script read back: $out"
	ok "sales's TABLE reset set from the console (its per-attachment postgres_query) and read back as its own"
	version="$(json_get "$out" "[s['version'] for s in r['sources'] if s['database'] == 'sales'][0]")"
	cr_edit '{"group": "a", "database": "sales", "level": "TABLE", "op": "default", "sql": ""}' "$version" ||
		fail "sales's TABLE script back to its default"
	out="$(cr_read a)" || fail "the cache reset scripts after the default"
	json_true "$out" "any(s['database'] == 'sales' and s['levels'][0]['origin'] == 'default' for s in r['sources'])" ||
		fail "sales's TABLE level after the default: $out"
	ok "back to its default"
}
