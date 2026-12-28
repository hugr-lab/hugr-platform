#!/usr/bin/env bash
# The front's TDS door against real nodes (spec 037), without Kubernetes: two nodes of hugr-node, node-1 of the
# resource group `general` and node-2 of `eu north`, the front's proxy over a static fleet (test/front/local), and the
# real clients - Microsoft's ODBC driver and FreeTDS. Each node's table `t` holds its label.
#
#   HUGR_NODE=<a hugr-node checkout, built> \
#   TDS_PYTHON=<a python with its test/e2e/tds/requirements.txt> test/front/tds.sh
set -euo pipefail
unset AI_AGENT CLAUDECODE # duckdb's CLI answers an agent in another format
HERE="$(cd "$(dirname "$0")" && pwd)"
NODE="${HUGR_NODE:?HUGR_NODE is a hugr-node checkout, built with the TDS door}"
PYTHON="${TDS_PYTHON:-python3}"
DUCKDB="$NODE/build/release/duckdb"
NODE_EXT="$NODE/build/release/extension/hugr_node/hugr_node.duckdb_extension"
BASE="${FRONT_TDS_PORT:-41840}"
WORK="$(mktemp -d)"
PIDS=()
cleanup() {
	exec 3>&- 4>&-
	for p in "${PIDS[@]}"; do kill "$p" 2>/dev/null || true; done
	rm -rf "$WORK"
}
trap cleanup EXIT
fail() {
	echo "FAIL: $*" >&2
	for f in "$WORK"/*.log; do echo "--- $f" >&2; tail -20 "$f" >&2; done
	exit 1
}
"$PYTHON" -c "import mssql_python, pymssql" || fail "the clients of duckdb-acl's test/e2e/tds/requirements.txt are not installed"
for port in $BASE $((BASE + 1)) $((BASE + 2)) $((BASE + 3)) $((BASE + 4)); do
	! (echo >"/dev/tcp/127.0.0.1/$port") 2>/dev/null || fail "port $port is taken (FRONT_TDS_PORT moves them)"
done
openssl req -x509 -newkey rsa:2048 -keyout "$WORK/key.pem" -out "$WORK/cert.pem" -days 2 -nodes \
	-subj "/CN=localhost" -addext "subjectAltName=DNS:localhost,IP:127.0.0.1" >/dev/null 2>&1

cd "$NODE/duckdb-acl" # the fixture issuer test/idp/s is read relative to its root; a token is minted, never printed
for role in near far; do
	python3 test/scripts/idp_fixtures.py mint "{\"iss\": \"test/idp/s\", \"aud\": \"api://acl-test\", \"exp\": 4102444800, \"sub\": \"$role\", \"roles\": [\"$role\"]}" >"$WORK/$role"
done

serve() { # <label> <group> <port> <fd>
	cat >"$WORK/$1.sql" <<SQL
SET secret_directory = '$WORK/$1.secrets';
LOAD '$NODE_EXT';
ATTACH ':memory:' AS phys;
CREATE TABLE phys.main.t AS SELECT '$1' AS v;
CREATE TABLE phys.main.big AS SELECT range AS id, 'a text of some length ' || range AS words FROM range(3000000);
ATTACH ':memory:' AS store;
SELECT acl_use_db('store', 'acl', true);
SET GLOBAL acl_allow_anonymous_admin = true;
SET GLOBAL acl_jwks_locations = 'test/idp/';
SELECT acl_define_issuer('test/idp/s', '{"url": "test/idp/s", "client": {"audiences": ["api://acl-test"], "roles_from": ["roles"]}}');
ACL ADMIN CREATE VIRTUAL CATALOG c;
ACL ADMIN CREATE VIRTUAL TABLE c.t AS phys.main.t;
ACL ADMIN CREATE VIRTUAL TABLE c.big AS phys.main.big;
ACL ADMIN CREATE RESOURCE GROUP general DEFAULT;
ACL ADMIN CREATE RESOURCE GROUP "eu north";
ACL ADMIN CREATE ROLE near;
ACL ADMIN CREATE ROLE far;
ACL ADMIN GRANT CATALOG c TO ROLE near WITH (select) MAIN;
ACL ADMIN GRANT CATALOG c TO ROLE far WITH (select) MAIN;
ACL ADMIN GRANT RESOURCE GROUP "eu north" TO ROLE far;
ACL ADMIN ALTER ROLE near SET DOORS (tds);
ACL ADMIN ALTER ROLE far SET DOORS (tds);
ACL ADMIN MAP CLAIM 'near' FROM CLIENT 'test/idp/s' TO ROLE near;
ACL ADMIN MAP CLAIM 'far' FROM CLIENT 'test/idp/s' TO ROLE far;
SET GLOBAL acl_allow_anonymous_admin = false;
SET GLOBAL acl_node_label = '$1';
SET GLOBAL acl_node_group = '$2';
SELECT 'open: ' || acl_tds_serve('tds://127.0.0.1:$3', '$WORK/cert.pem', '$WORK/key.pem');
SQL
	mkfifo "$WORK/$1.in"
	"$DUCKDB" -unsigned -batch -noheader -list <"$WORK/$1.in" >"$WORK/$1.log" 2>&1 &
	PIDS+=($!)
	eval "exec $4>\"\$WORK/\$1.in\"" # held open until the run ends: the node serves until then
	cat "$WORK/$1.sql" >&"$4"
}
serve node-1 general $((BASE + 1)) 3
serve node-2 "eu north" $((BASE + 2)) 4
(cd "$HERE/../.." && GOWORK=off go build -o "$WORK/front" ./test/front/local) || fail "the local front does not build"
"$WORK/front" -flight "127.0.0.1:$((BASE + 3))" -quack "127.0.0.1:$((BASE + 4))" -tds "127.0.0.1:$BASE" \
	-cert "$WORK/cert.pem" -key "$WORK/key.pem" -node "node-1=127.0.0.1:0:0:$((BASE + 1))@general" \
	-node "node-2=127.0.0.1:0:0:$((BASE + 2))@eu north" >"$WORK/front.log" 2>&1 &
PIDS+=($!)
for log in node-1 node-2; do
	for _ in $(seq 150); do grep -q "open: tds" "$WORK/$log.log" && break; sleep 0.2; done
	grep -q "open: tds" "$WORK/$log.log" || fail "$log did not open its door"
done

"$PYTHON" "$HERE/tds_client.py" "$BASE" "$((BASE + 1))" "$WORK" || fail "a check of the clients did not hold"

# Go's driver, the demo's checker (test/demo/lib/tds.sh): a token over TDS 7.4 and 8, the certificate verified
(cd "$HERE/../demo/check" && GOWORK=off go build -o "$WORK/check" .) || fail "the demo's checker does not build"
for strict in false true; do
	for who in "near node-1" "far node-2"; do
		got="$("$WORK/check" -tds "127.0.0.1:$BASE" -token-file "$WORK/${who% *}" -server-name localhost -ca "$WORK/cert.pem" \
			-tds-strict=$strict -sql "SELECT v FROM t" 2>&1)" || fail "Go, strict $strict, ${who% *}: $got"
		[ "$got" = "${who#* }" ] || fail "Go, strict $strict, ${who% *} is served by $got"
	done
done
echo "ok   Go's driver over TDS 7.4 and TDS 8, the certificate verified"

grep -q '"msg":"re-seat".*"node":"node-1","reason":"wrong_resource_group"' "$WORK/front.log" || fail "no re-seat in the log"
if grep -Eq 'eyJ|"(near|far)"|no-such-user' "$WORK/front.log"; then fail "the front logged a login"; fi
echo "PASS: SQL Server's clients through the front"
