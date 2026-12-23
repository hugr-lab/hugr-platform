# shellcheck shell=bash
# The load's big data (spec 034): TPC-H made in the cluster by duckdb's own generator - a DuckLake on the run's storage
# account (its catalog in the sources' PostgreSQL) and a smaller one in PostgreSQL, for joins across the two. The loader
# computes each class's answer over the data it made ($WORK/load/tpch-answers.txt); the clients compare.
if [ "${LOAD_SIZE:-small}" = full ]; then
	LOAD_SF="${LOAD_SF:-100}" LOAD_PG_SF="${LOAD_PG_SF:-10}"
else
	LOAD_SF="${LOAD_SF:-1}" LOAD_PG_SF="${LOAD_PG_SF:-0.1}"
fi
TPCH_CONTAINER=lake
tpch_url() { echo "abfss://$TPCH_CONTAINER@hugrdemo${RUN_ID}lake.dfs.core.windows.net/tpch/"; }
tpch_ready() { [ -s "$WORK/load/tpch-answers.txt" ]; }

# tpch_answers: name|sql over lake (the DuckLake) and pgh (PostgreSQL) - the classes that expect one value
tpch_answers() {
	cat <<'TXT'
tpch_total|SELECT count(*) || ':' || sum(l_extendedprice * l_discount) FROM lake.lineitem
tpch_pushdown|SELECT count(*) || ':' || sum(l_quantity) FROM pgh.lineitem WHERE l_shipdate BETWEEN DATE '1994-01-01' AND DATE '1994-03-31' AND l_discount = 0.05
tpch_join|SELECT count(*) || ':' || sum(l.l_quantity) FROM lake.lineitem l JOIN lake.orders o ON l.l_orderkey = o.o_orderkey WHERE o.o_orderdate = DATE '1995-03-15' AND l.l_shipdate BETWEEN DATE '1995-03-15' AND DATE '1995-08-31'
tpch_cross_source|SELECT count(*) || ':' || sum(o.o_totalprice) FROM pgh.orders p JOIN lake.orders o USING (o_orderkey) WHERE p.o_orderdate BETWEEN DATE '1996-01-01' AND DATE '1996-01-31'
TXT
}

install_tpch() {
	step "TPC-H: scale $LOAD_SF in a DuckLake on Azure storage, scale $LOAD_PG_SF in PostgreSQL"
	local pod key part parts lake
	LAKE="hugrdemo${RUN_ID}lake" lake="$(tpch_url)"
	azs storage account show -g "$AKS_RG" -n "$LAKE" -o none 2>/dev/null ||
		azs storage account create -g "$AKS_RG" -n "$LAKE" --sku Standard_LRS --kind StorageV2 --hns true \
			--min-tls-version TLS1_2 --allow-blob-public-access false -o none || fail "the storage account $LAKE"
	secret_file lake-key azs storage account keys list -g "$AKS_RG" -n "$LAKE" --query '[0].value' -o tsv >/dev/null
	key="$(secret_value lake-key)"
	(
		export AZURE_STORAGE_ACCOUNT="$LAKE" AZURE_STORAGE_KEY="$key"
		az storage fs create -n "$TPCH_CONTAINER" -o none 2>/dev/null || true
	)
	pod="$(k -n "$SOURCES_NS" get pod -l app=pg -o jsonpath='{.items[0].metadata.name}')"
	k -n "$SOURCES_NS" exec -i "$pod" -- psql -q -v ON_ERROR_STOP=1 -U postgres >/dev/null <<SQL || fail "the databases of TPC-H"
SELECT 'CREATE ROLE tpch LOGIN' WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'tpch')\gexec
ALTER ROLE tpch PASSWORD '$(secret_value load-pg-tpch)';
SELECT 'CREATE DATABASE tpch OWNER tpch' WHERE NOT EXISTS (SELECT 1 FROM pg_database WHERE datname = 'tpch')\gexec
SELECT 'CREATE DATABASE tpch_catalog OWNER tpch' WHERE NOT EXISTS (SELECT 1 FROM pg_database WHERE datname = 'tpch_catalog')\gexec
SQL
	# made in parts of one scale each: a part fits the Job's memory whatever the scale
	parts="$(python3 -c 'import math, sys; print(max(1, math.ceil(float(sys.argv[1]))))' "$LOAD_SF")"
	{
		cat <<SQL
INSTALL azure; LOAD azure; INSTALL tpch; LOAD tpch; INSTALL postgres; LOAD postgres; INSTALL ducklake; LOAD ducklake;
CREATE SECRET lake_key (TYPE azure, CONNECTION_STRING 'DefaultEndpointsProtocol=https;AccountName=$LAKE;AccountKey=$key;EndpointSuffix=core.windows.net');
SET temp_directory = '/var/lib/hugr-node/tmp';
SET preserve_insertion_order = false;
ATTACH 'host=pg.$SOURCES_NS.svc dbname=tpch user=tpch password=$(secret_value load-pg-tpch)' AS pgh (TYPE postgres);
ATTACH 'ducklake:postgres:host=pg.$SOURCES_NS.svc dbname=tpch_catalog user=tpch password=$(secret_value load-pg-tpch)' AS lake (DATA_PATH '$lake');
SELECT 'start ' || epoch(get_current_timestamp())::BIGINT;
ATTACH '/var/lib/hugr-node/part.db' AS part; USE part;
SQL
		for part in $(seq 0 $((parts - 1))); do
			echo "CALL dbgen(sf = $LOAD_SF, children = $parts, step = $part);"
			for t in lineitem orders customer; do
				if [ "$part" = 0 ]; then
					echo "DROP TABLE IF EXISTS lake.$t; CREATE TABLE lake.$t AS FROM $t LIMIT 0;"
					[ "$t" != lineitem ] || echo "ALTER TABLE lake.lineitem SET PARTITIONED BY (year(l_shipdate), month(l_shipdate));"
				fi
				echo "INSERT INTO lake.$t FROM $t;"
			done
			echo "DROP TABLE lineitem; DROP TABLE orders; DROP TABLE customer; DROP TABLE part; DROP TABLE partsupp; DROP TABLE supplier; DROP TABLE nation; DROP TABLE region;"
		done
		echo "SELECT 'lake ' || epoch(get_current_timestamp())::BIGINT;"
		echo "CALL dbgen(sf = $LOAD_PG_SF);"
		for t in lineitem orders; do echo "DROP TABLE IF EXISTS pgh.$t; CREATE TABLE pgh.$t AS FROM $t;"; done
		# one command a call: postgres_execute prepares its text
		for sql in 'CREATE INDEX ON lineitem (l_shipdate)' 'CREATE INDEX ON orders (o_orderdate)' ANALYZE; do
			echo "CALL postgres_execute('pgh', '$sql');"
		done
		echo "SELECT 'postgres ' || epoch(get_current_timestamp())::BIGINT;"
		tpch_answers | while IFS='|' read -r name sql; do
			# the generator's own || is no field's end: read puts the rest of the line into sql
			echo "SELECT 'answer $name ' || ($sql);"
		done
	} >"$WORK/load-tpch.sql"
	LOAD_JOB_TIMEOUT="${LOAD_TPCH_TIMEOUT:-10800s}" load_job load-tpch "$WORK/load-tpch.sql"
	mkdir -p "$WORK/load"
	sed -n 's/^"\{0,1\}answer \([a-z_]*\) \([^"]*\)"\{0,1\}$/\1|\2/p' "$WORK/load-tpch.log" >"$WORK/load/tpch-answers.txt"
	[ "$(wc -l <"$WORK/load/tpch-answers.txt")" -eq "$(tpch_answers | wc -l)" ] || fail "TPC-H's answers ($WORK/load-tpch.log)"
	cat >"$WORK/load-tpch-policy.in.sql" <<SQL
INSTALL postgres_scanner FROM platform; LOAD postgres_scanner FROM platform;
INSTALL ducklake FROM platform; LOAD ducklake FROM platform; INSTALL azure FROM platform; LOAD azure FROM platform;
CREATE OR REPLACE PERSISTENT SECRET load_tpch_pg IN owner (TYPE postgres, HOST 'pg.$SOURCES_NS.svc', PORT '5432',
    DATABASE 'tpch', USER 'tpch', PASSWORD '$(secret_value load-pg-tpch)');
CREATE OR REPLACE PERSISTENT SECRET load_tpch_meta IN owner (TYPE postgres, HOST 'pg.$SOURCES_NS.svc', PORT '5432',
    DATABASE 'tpch_catalog', USER 'tpch', PASSWORD '$(secret_value load-pg-tpch)');
CREATE OR REPLACE PERSISTENT SECRET load_tpch IN owner (TYPE ducklake, METADATA_PATH '', DATA_PATH '$lake',
    METADATA_PARAMETERS MAP {'TYPE': 'postgres', 'SECRET': 'load_tpch_meta'});
-- the nodes' own, the DuckLake's container only: people/ is the people's
CREATE OR REPLACE PERSISTENT SECRET load_tpch_files IN owner (TYPE azure, SCOPE 'abfss://$TPCH_CONTAINER@$LAKE.dfs.core.windows.net/',
    CONNECTION_STRING 'DefaultEndpointsProtocol=https;AccountName=$LAKE;AccountKey=$key;EndpointSuffix=core.windows.net');
$(for s in load_tpch_pg load_tpch_meta load_tpch load_tpch_files; do
		echo "CALL owner.grant_secret('$s', '$NODES_PRINCIPAL', ['use']);"
		echo "CALL owner.grant_secret('$s', 'role:demo_seeder', ['use']);"
	done)
DETACH owner;
ATTACH 'tresor:$TRESOR_HOST' AS owner (SECRET seeder);
ATTACH '' AS tpch_pg (TYPE postgres, SECRET load_tpch_pg);
ATTACH 'load_tpch' AS tpch_lake (TYPE ducklake);
ATTACH '' AS pg (TYPE postgres, SECRET hugr_policy_catalog);
SELECT acl_use_db('pg', 'acl');
SET GLOBAL acl_allow_anonymous_admin = true;
$(once_source tpch_pg '' postgres load_tpch_pg '{}')
$(once_source tpch_lake load_tpch ducklake '' '{}')
ACL ADMIN CREATE VIRTUAL CATALOG IF NOT EXISTS tpch COMMENT 'TPC-H, scale $LOAD_SF (DuckLake on Azure storage)';
ACL ADMIN CREATE VIRTUAL CATALOG IF NOT EXISTS tpch_oltp COMMENT 'TPC-H, scale $LOAD_PG_SF (PostgreSQL)';
$(for t in lineitem orders customer; do echo "ACL ADMIN CREATE OR REPLACE VIRTUAL TABLE tpch.$t AS tpch_lake.main.$t;"; done)
$(for t in lineitem orders; do echo "ACL ADMIN CREATE OR REPLACE VIRTUAL TABLE tpch_oltp.$t AS tpch_pg.public.$t;"; done)
$(for r in load_reader load_person; do for c in tpch tpch_oltp; do echo "ACL ADMIN GRANT CATALOG $c TO ROLE $r WITH (select);"; done; done)
ACL ADMIN GRANT TABLE tpch.customer TO ROLE load_reader MASK (c_phone AS '***');
SELECT 'version:' || acl_cluster_version();
SET GLOBAL acl_allow_anonymous_admin = false;
SQL
	tresor_job load-tpch-policy "$WORK/load-tpch-policy.in.sql"
	grep -q 'version:' "$WORK/load-tpch-policy.log" || fail "TPC-H's policy ($WORK/load-tpch-policy.log)"
	ok "TPC-H: $(sed -n 's/^\(tpch_total|[0-9]*\).*/\1/p' "$WORK/load/tpch-answers.txt" | cut -d'|' -f2) lines of lineitem in the DuckLake; the answers in $WORK/load/tpch-answers.txt"
}
