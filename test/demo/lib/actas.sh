# shellcheck shell=bash
# The demo's check of a service's pool (duckdb-acl spec 223, tresor spec 061, hugr-node spec 064): a service holds ONE
# session of its own principal on the platform and runs its users' statements on it, each with the user's token as
# x-acl-act-as - the user's rights, the user's secrets, the pool's resource group.

ACTAS_URL="https://files.actas.example/"

# check_act_as: the pool demo-pool (role mcp_pool, resource group a) may act for analyst_a and analyst_b. A secret of
# tresor-server's is analyst_a's (role:analyst_a); demo.my_secret is an administrator's function whose body is a call in
# the user's context (acl_user_call: which_secret, so the answer names the secret, never its value). Through the front,
# on one session of the pool's:
#   - the pool reads nothing of its own; acting, it reads what the analyst reads; it may not act for the admin
#   - in the user's context analyst_a's secret is found in tresor's storage, analyst_b's call finds none
#   - a temp table analyst_a makes in a session of its own is refused under the header (a statement, not a session)
#   - after the secret's use is revoked from role:analyst_a in tresor-server, the session's NEXT statement finds none
# and the records reach the collector naming the pool: acl's statement records (acl.actor.*), tresor's session_grant and
# lookup records (tresor.actor).
check_act_as() {
	step "a service's pool acts for its users through the front (duckdb-acl spec 223, tresor spec 061)"
	local out sub n
	secret_file actas-token openssl rand -hex 24 >/dev/null
	cat >"$WORK/act-as.in.sql" <<SQL
INSTALL postgres_scanner FROM platform;
LOAD postgres_scanner FROM platform;
CREATE OR REPLACE PERSISTENT SECRET actas_a IN owner (TYPE http, BEARER_TOKEN '$(secret_value actas-token)',
    SCOPE '$ACTAS_URL');
CALL owner.grant_secret('actas_a', 'role:analyst_a', ['use']);
ATTACH '' AS pg (TYPE postgres, SECRET hugr_policy_catalog);
SELECT acl_use_db('pg', 'acl');
SET GLOBAL acl_allow_anonymous_admin = true;
ACL ADMIN CREATE ROLE IF NOT EXISTS mcp_pool;
ACL ADMIN GRANT RESOURCE GROUP a TO ROLE mcp_pool;
ACL ADMIN ALTER ROLE mcp_pool SET ACT FOR ROLES (analyst_a, analyst_b);
-- analyst_a may make temps in a session of its own: under the pool's header it may not
ACL ADMIN GRANT CATALOG demo TO ROLE analyst_a WITH (select, temp) MAIN;
ACL ADMIN GRANT FUNCTION which_secret TABLE TO ROLE analyst_a;
ACL ADMIN GRANT FUNCTION which_secret TABLE TO ROLE analyst_b;
ACL ADMIN CREATE OR REPLACE VIRTUAL TABLE FUNCTION demo.my_secret(url VARCHAR) RETURNS TABLE (name VARCHAR, storage VARCHAR)
    AS SELECT * FROM acl_user_call('SELECT name, storage FROM which_secret(\$1, ''http'')', acl_arg(1));
SELECT 'version:' || acl_cluster_version();
SET GLOBAL acl_allow_anonymous_admin = false;
SQL
	tresor_job act-as "$WORK/act-as.in.sql"
	grep -q '^"\{0,1\}version:' "$WORK/act-as.log" || {
		tail -40 "$WORK/act-as.log" | redact >&2
		fail "the pool's policy and analyst_a's secret were not written"
	}
	ok "mcp_pool acts for analyst_a and analyst_b; analyst_a's secret actas_a in tresor-server; demo.my_secret calls in the user's context"

	cat >"$WORK/act-as.steps" <<STEPS
pool	SELECT count(*) FROM demo.orders
analyst-a	SELECT count(*) FROM demo.orders
analyst-b	SELECT count(*) FROM demo.orders
admin	SELECT count(*) FROM demo.orders
analyst-a	SELECT name, storage FROM demo.my_secret('${ACTAS_URL}x')
analyst-b	SELECT name, storage FROM demo.my_secret('${ACTAS_URL}x')
analyst-a	CREATE TEMP TABLE actas_t AS SELECT 1
wait	$WORK/act-as.revoked
analyst-a	SELECT name, storage FROM demo.my_secret('${ACTAS_URL}x')
analyst-a	SELECT count(*) FROM demo.orders
STEPS
	local own
	own="$(via_front analyst-a "SELECT count(*) FROM demo.orders")" || fail "analyst_a's own read: $own"
	# the grant's temp reaches the nodes with the catalog's next version too
	eventually 90 "analyst_a makes a temp in a session of its own" via_front analyst-a "CREATE TEMP TABLE actas_own AS SELECT 1"
	rm -f "$WORK/act-as.revoked" "$WORK/act-as.out"
	# the policy reaches the nodes with the catalog's next version: until then the pool may act for nobody
	eventually 90 "the nodes know mcp_pool may act for analyst_a" pool_acts_for analyst-a
	# the checker itself in the background, never a function (bash 5 keeps a backgrounded function's inherited pipes)
	act_as_command "$WORK/act-as.steps"
	"${ACT_AS[@]}" >"$WORK/act-as.out" 2>"$WORK/act-as.err" &
	local checker=$!
	eventually 120 "the pool's first steps ran" grep -q '^7 ' "$WORK/act-as.out"
	cat >"$WORK/act-as-revoke.in.sql" <<SQL
CALL owner.revoke_secret('actas_a', 'role:analyst_a');
SQL
	tresor_job act-as-revoke "$WORK/act-as-revoke.in.sql"
	touch "$WORK/act-as.revoked"
	wait "$checker" || fail "the pool's session: $(redact <"$WORK/act-as.err")"
	sed 's/^/    /' "$WORK/act-as.out"
	sub="$(sed -n 's/^pool: //p' "$WORK/act-as.out")"
	[ -n "$sub" ] || fail "the pool's subject"
	step_is 1 pool 'refused: *'
	step_is 2 analyst-a "$own"
	step_is 3 analyst-b "$own"
	step_is 4 admin 'refused: *'
	step_is 5 analyst-a $'actas_a\t*'
	step_is 6 analyst-b ''
	step_is 7 analyst-a 'refused: *'
	ok "one session of the pool's: nothing of its own, analyst_a's and analyst_b's reads as theirs, the admin refused, analyst_a's temp refused (its own session makes one)"
	ok "in the user's context analyst_a's secret is tresor's ($(step_of 5 analyst-a | cut -f2)), analyst_b's call finds none"
	step_is 9 analyst-a ''
	step_is 10 analyst-a "$own"
	ok "the use revoked in tresor-server: the session's next statement finds no secret; the read itself still answers"

	eventually 90 "acl's record of a statement the pool ran for analyst_a" otel_has_log \
		'r["attrs"].get("acl.kind") == "statement" and "analyst_a" in str(r["attrs"].get("acl.roles")) and r["attrs"].get("acl.actor.subject") == "'"$sub"'" and r["attrs"].get("acl.actor.session")'
	eventually 90 "tresor's delegation grant for the pool's record" otel_has_log \
		'r["scope"] == "tresor" and r["attrs"].get("tresor.kind") == "session_grant" and r["attrs"].get("tresor.detail") == "obtained" and str(r["attrs"].get("tresor.actor")).endswith("|'"$sub"'") and r["attrs"].get("tresor.actor_session")'
	eventually 90 "tresor's lookup in analyst_a's context, naming the pool" otel_has_log \
		'r["scope"] == "tresor" and r["attrs"].get("tresor.kind") == "lookup" and str(r["attrs"].get("tresor.actor")).endswith("|'"$sub"'")'
	ok "the collector has acl's records with the pool as acl.actor.*, tresor's session_grant and lookup with tresor.actor"
}

# act_as_command <steps>: ACT_AS, the checker as the pool through the front (test/demo/check -steps), its users the
# analysts and the admin; the front's port is forwarded first (via_front's)
act_as_command() {
	front_port || fail "the front's port"
	# shellcheck disable=SC2046 # the IdP's flags are words
	ACT_AS=("$CHECKER" $(token_flags) -client "$(principal_id pool)" -secret-file "$WORK/secrets/principal-pool"
		-node "127.0.0.1:$(cat "$WORK/ports/front")" -server-name hugr-front.hugr.svc -ca "$WORK/ca.crt"
		-steps "$1" -timeout 600s
		-act "analyst-a=$(principal_id analyst-a):$WORK/secrets/principal-analyst-a"
		-act "analyst-b=$(principal_id analyst-b):$WORK/secrets/principal-analyst-b"
		-act "admin=$(principal_id admin):$WORK/secrets/principal-admin")
}

# pool_acts_for <user>: a session of the pool's runs a statement for the user
pool_acts_for() {
	printf '%s\tSELECT 1\n' "$1" >"$WORK/act-as.probe"
	act_as_command "$WORK/act-as.probe"
	[ "$(bounded 120 "${ACT_AS[@]}" 2>/dev/null | sed -n 2p)" = "1 $1: 1" ]
}

# front_port: one front pod's Flight port forwarded (as via_front's)
front_port() {
	[ -s "$WORK/ports/front" ] && return 0
	forward hugr "pod/$(front_pod)" 32010 >"$WORK/ports/front.new" && mv "$WORK/ports/front.new" "$WORK/ports/front"
}

# step_of <n> <who>: the step's answer; step_is <n> <who> <pattern>: it matches (a glob)
step_of() { sed -n "s/^$1 $2: //p" "$WORK/act-as.out"; }
step_is() {
	local got
	got="$(step_of "$1" "$2")"
	grep -q "^$1 $2:" "$WORK/act-as.out" || fail "the pool's step $1 ($2) did not run"
	# shellcheck disable=SC2053 # the pattern is a glob
	[[ "$got" == $3 ]] || fail "the pool's step $1 ($2): '$got', not '$3'"
}
