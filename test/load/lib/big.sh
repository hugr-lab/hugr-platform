# shellcheck shell=bash
# The big catalog of the load (spec 034): LOAD_OBJECTS objects of one virtual catalog `big` over real tables of the
# sources' PostgreSQL (the database big), and LOAD_ROLES roles, nearly all of them held by nobody - each with a
# catalog grant under a row filter and LOAD_ROLE_GRANTS object grants with a column list and a mask.
# The statements are written inside the Job by duckdb itself: a Secret holds at most 1 MiB, they are several.
if [ "${LOAD_SIZE:-small}" = full ]; then
	LOAD_OBJECTS="${LOAD_OBJECTS:-20000}" LOAD_ROLES="${LOAD_ROLES:-2000}"
else
	LOAD_OBJECTS="${LOAD_OBJECTS:-2000}" LOAD_ROLES="${LOAD_ROLES:-200}"
fi
LOAD_ROLE_GRANTS="${LOAD_ROLE_GRANTS:-10}"
BIG_SCHEMAS=$((LOAD_OBJECTS / 100))
BIG_TABLES=$((LOAD_OBJECTS * 7 / 10)) BIG_VIEWS=$((LOAD_OBJECTS * 2 / 10)) BIG_FUNCTIONS=$((LOAD_OBJECTS / 10))
# the roles the clients hold, by the role their token says: the first BIG_HELD, a reader 10 of them, a person 40, the
# other area's one
BIG_HELD=50

# big_source_sql: the tables themselves, for psql on the database big - t<i> in s<i % schemas>, 10 to 40 columns, 20
# rows of ten tenants; committed 200 at a time (PostgreSQL's lock table)
big_source_sql() {
	cat <<SQL
DO \$big\$
DECLARE i int; cols text; vals text; s text;
BEGIN
  FOR i IN 0..$((BIG_SCHEMAS - 1)) LOOP
    EXECUTE format('CREATE SCHEMA IF NOT EXISTS %I', 's' || lpad(i::text, 3, '0'));
  END LOOP;
  COMMIT;
  FOR i IN 0..$((BIG_TABLES - 1)) LOOP
    s := 's' || lpad((i % $BIG_SCHEMAS)::text, 3, '0');
    SELECT string_agg(format('c%s %s', j, (ARRAY['integer', 'text', 'numeric(18,2)', 'timestamp'])[j % 4 + 1]), ', '),
           string_agg((ARRAY[format('(g * %s)', j), format('(''v'' || g * %s)', j), format('(g * %s.25)', j),
                             format('(timestamp ''2024-01-01'' + g * interval ''%s hours'')', j)])[j % 4 + 1], ', ')
      INTO cols, vals FROM generate_series(1, 8 + i % 31) j;
    EXECUTE format('CREATE TABLE IF NOT EXISTS %I.%I (id integer, tenant integer, %s)', s, 't' || lpad(i::text, 5, '0'), cols);
    EXECUTE format('INSERT INTO %I.%I SELECT g, g %% 10, %s FROM generate_series(1, 20) g
                    WHERE NOT EXISTS (SELECT 1 FROM %I.%I)', s, 't' || lpad(i::text, 5, '0'), vals, s, 't' || lpad(i::text, 5, '0'));
    IF i % 200 = 199 THEN COMMIT; END IF;
  END LOOP;
END \$big\$;
SQL
}

# big_policy_sql <the source's alias> <a directory the Job may write>: the policy's statements generated, then run, each
# kind timed. The catalog grants come before the objects: one with a row filter is probed against every relation there is
big_policy_sql() {
	local src="$1" dir="$2" kind
	echo ".mode list"
	echo ".headers off"
	big_kind() { # <name> <count> <the statement of i, as a duckdb expression>
		echo ".once $dir/$1.sql"
		echo "SELECT $3 FROM range($2) r(i) ORDER BY i;"
	}
	local t="printf('s%03d.t%05d', i % $BIG_SCHEMAS, i)"
	big_kind role "$LOAD_ROLES" "printf('ACL ADMIN CREATE ROLE IF NOT EXISTS big_%04d;', i)"
	big_kind catalog_grant "$LOAD_ROLES" \
		"printf('ACL ADMIN GRANT CATALOG big TO ROLE big_%04d WITH (select) RLS (tenant = %d);', i, i % 10)"
	big_kind table "$BIG_TABLES" \
		"'ACL ADMIN CREATE OR REPLACE VIRTUAL TABLE big.' || $t || ' AS $src.' || $t || ';'"
	big_kind view "$BIG_VIEWS" "printf('ACL ADMIN CREATE OR REPLACE VIRTUAL VIEW big.s%03d.v%05d AS SELECT * FROM $src.', i % $BIG_SCHEMAS, i)
		|| printf('s%03d.t%05d WHERE id > 0;', (i % $BIG_TABLES) % $BIG_SCHEMAS, i % $BIG_TABLES)"
	big_kind function "$BIG_FUNCTIONS" "printf('ACL ADMIN ADD TABLE FUNCTION big.s%03d.f%05d MACRO ''SELECT id, tenant FROM $src.', i % $BIG_SCHEMAS, i)
		|| printf('s%03d.t%05d WHERE id >= acl_arg(1)'';', (i % $BIG_TABLES) % $BIG_SCHEMAS, i % $BIG_TABLES)"
	# an object grant: the table's first columns, one of them masked - 7919 is prime to the tables' number
	big_kind object_grant "$((LOAD_ROLES * LOAD_ROLE_GRANTS))" "printf('ACL ADMIN GRANT TABLE big.s%03d.t%05d TO ROLE big_%04d COLUMNS (id, tenant, c1, c2) MASK (c1 AS NULL);',
		((i * 7919) % $BIG_TABLES) % $BIG_SCHEMAS, (i * 7919) % $BIG_TABLES, i // $LOAD_ROLE_GRANTS)"
	cat <<SQL
ACL ADMIN CREATE VIRTUAL CATALOG IF NOT EXISTS big COMMENT 'spec 034: $LOAD_OBJECTS objects';
SELECT 'big start ' || epoch(get_current_timestamp())::BIGINT;
SQL
	for kind in role catalog_grant table view function object_grant; do
		echo ".output /dev/null"
		echo ".read $dir/$kind.sql"
		echo ".output"
		echo "SELECT 'big $kind ' || epoch(get_current_timestamp())::BIGINT;"
	done
}

# big_roles_sql: who of the clients holds which of the big catalog's roles - one value of a token maps to many
big_roles_sql() {
	local i
	for i in $(seq 0 9); do printf "ACL ADMIN MAP CLAIM 'load_reader' FROM CLIENT demo TO ROLE big_%04d;\n" "$i"; done
	for i in $(seq 0 39); do printf "ACL ADMIN MAP CLAIM 'load_person' FROM CLIENT demo TO ROLE big_%04d;\n" "$i"; done
	printf "ACL ADMIN MAP CLAIM 'load_other' FROM CLIENT demo TO ROLE big_%04d;\n" "$((BIG_HELD - 1))"
	# a mapped value is no longer the role of its own name: said too
	for i in load_reader load_person load_other; do echo "ACL ADMIN MAP CLAIM '$i' FROM CLIENT demo TO ROLE $i;"; done
}

# install_big: the database big and its tables, its source in the profile, the catalog and the roles over it - after
# install_policy (the clients' roles). How long each kind took is in $WORK/load/big.txt.
# acl_check_catalog says rls_unchecked of these grants, rightly: they were written before the objects. To check them
# (ANALYZE VIRTUAL CATALOG) is every grant times every object, so the run's verdict leaves that code out.
install_big() {
	step "the big catalog: $LOAD_OBJECTS objects in $BIG_SCHEMAS schemas, $LOAD_ROLES roles ($BIG_HELD of them held), $((LOAD_ROLES * LOAD_ROLE_GRANTS)) object grants"
	local pod dir=/var/lib/hugr-node/big
	pod="$(k -n "$SOURCES_NS" get pod -l app=pg -o jsonpath='{.items[0].metadata.name}')"
	k -n "$SOURCES_NS" exec -i "$pod" -- psql -q -v ON_ERROR_STOP=1 -U postgres >/dev/null <<SQL || fail "the database big"
SELECT 'CREATE DATABASE big' WHERE NOT EXISTS (SELECT 1 FROM pg_database WHERE datname = 'big')\gexec
SELECT 'CREATE ROLE big_reader LOGIN' WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'big_reader')\gexec
ALTER ROLE big_reader PASSWORD '$(secret_value load-pg-big)';
SQL
	big_source_sql | k -n "$SOURCES_NS" exec -i "$pod" -- psql -q -v ON_ERROR_STOP=1 -U postgres -d big >/dev/null ||
		fail "the tables of big"
	k -n "$SOURCES_NS" exec "$pod" -- psql -q -v ON_ERROR_STOP=1 -U postgres -d big -c 'GRANT pg_read_all_data TO big_reader' \
		-c ANALYZE >/dev/null || fail "big_reader's rights"
	{
		cat <<SQL
INSTALL postgres_scanner FROM platform; LOAD postgres_scanner FROM platform;
CREATE OR REPLACE PERSISTENT SECRET load_pg_big IN owner (TYPE postgres, HOST 'pg.$SOURCES_NS.svc', PORT '5432',
    DATABASE 'big', USER 'big_reader', PASSWORD '$(secret_value load-pg-big)');
CALL owner.grant_secret('load_pg_big', '$NODES_PRINCIPAL', ['use']);
CALL owner.grant_secret('load_pg_big', 'role:demo_seeder', ['use']);
DETACH owner;
ATTACH 'tresor:$TRESOR_HOST' AS owner (SECRET seeder);
ATTACH '' AS big_pg (TYPE postgres, SECRET load_pg_big);
ATTACH '' AS pg (TYPE postgres, SECRET hugr_policy_catalog);
SELECT acl_use_db('pg', 'acl');
SET GLOBAL acl_allow_anonymous_admin = true;
$(once_source big_pg '' postgres load_pg_big '{}')
ACL ADMIN CREATE ROLE IF NOT EXISTS load_person;
ACL ADMIN GRANT RESOURCE GROUP users TO ROLE load_person;
-- hugr-node v0.6.10 computes every role's rights on every object for the note after a grant, once a group's sources are a
-- list (etl's are): 10 s a grant at 2,000 objects and 200 roles (hugr-node spec 068). No list from here on, so etl
-- attaches every source, lazily or not; the line goes with the release that has 068
SELECT acl_cluster_sources('reset', 'etl', '');
.shell mkdir -p $dir
SQL
		big_policy_sql big_pg "$dir"
		big_roles_sql
		echo "SELECT 'big done ' || epoch(get_current_timestamp())::BIGINT;"
		echo "SET GLOBAL acl_allow_anonymous_admin = false;"
	} >"$WORK/load-big.in.sql"
	TRESOR_JOB_TIMEOUT="${LOAD_BIG_TIMEOUT:-10800s}" tresor_job load-big "$WORK/load-big.in.sql"
	mkdir -p "$WORK/load"
	sed -n 's/^"\{0,1\}\(big [a-z_]* [0-9]*\).*/\1/p' "$WORK/load-big.log" | python3 -c '
import sys
counts = dict(a.split("=") for a in sys.argv[1:])
last = None
for line in sys.stdin:
    _, kind, at = line.split()
    if kind in counts:
        s = int(at) - last
        print(f"{kind:14s} {counts[kind]:>6s} in {s:5d} s, {1000 * s / max(int(counts[kind]), 1):6.1f} ms each")
    last = int(at)' role="$LOAD_ROLES" catalog_grant="$LOAD_ROLES" table="$BIG_TABLES" view="$BIG_VIEWS" \
		function="$BIG_FUNCTIONS" object_grant="$((LOAD_ROLES * LOAD_ROLE_GRANTS))" >"$WORK/load/big.txt"
	[ "$(wc -l <"$WORK/load/big.txt")" -eq 6 ] || fail "the big catalog was not written whole ($WORK/load-big.log)"
	sed 's/^/    /' "$WORK/load/big.txt"
	ok "the big catalog"
}
