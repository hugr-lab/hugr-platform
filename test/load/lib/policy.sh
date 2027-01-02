# shellcheck shell=bash
# The load test's policy (spec 020), written as the demo's seed writes its own - one Job on the node's image, as the
# seeder (tresor's administrator) and the database's operator (an anonymous administrator in the Job's own process):
#   - the sources' secrets in tresor, granted to the nodes;
#   - the profile: the scanners from duckdb's repositories and hugr-lab's (mssql), the sources, etl's own source set;
#   - the roles load_reader (the people: a slice by their token's region) and load_etl, the resource groups users and
#     etl with their limits, bound to them;
#   - the virtual catalogs over the sources: sales (northwind), hr (Adventure Works), taxi (the DuckLake), weather
#     (Iceberg), files (payments as parquet, the JSON service's rates).
# The principals are the realm's (HUGR_DEMO_EXTRA_PRINCIPALS): load-eu and load-us (load_reader, region eu / us),
# load-etl (load_etl), load-other (load_other: the other area's catalog only - its refusals), load-admin (load_admin:
# the administrator who changes the catalog while the load runs, spec 028).
LOAD_PRINCIPALS="load-eu:load_reader:region=eu load-us:load_reader:region=us load-etl:load_etl load-other:load_other load-admin:load_admin"

# mssql's version in hugr-lab's repository (the source hugr): a release candidate is taken only by its version
LOAD_MSSQL_VERSION="${LOAD_MSSQL_VERSION:-v0.4.0-rc1}"

# the regions as northwind's ship countries: what a reader of a region sees of the orders
EU_COUNTRIES="'Austria','Belgium','Denmark','Finland','France','Germany','Ireland','Italy','Norway','Poland','Portugal','Spain','Sweden','Switzerland','UK'"

# once_extension <name> <repository>, once_source <alias> <path> <type> <secret> <options json>: a profile item written
# only when the profile lacks it - CLUSTER INSTALL EXTENSION refuses an extension it has, and an ATTACH over an alias
# re-points the source
once_extension() {
	echo "SELECT acl_cluster_extension('install', '', '$1', '', '$2', '')
    WHERE NOT EXISTS (SELECT 1 FROM acl_cluster_items() WHERE kind = 'extension' AND name = '$1');"
}
once_source() {
	echo "SELECT acl_cluster_attach('', '$1', '$2', '$3', '$4', '$5', '', '')
    WHERE NOT EXISTS (SELECT 1 FROM acl_cluster_items() WHERE kind = 'source' AND name = '$1');"
}

# the profile's extension items, first and alone (spec 021, hugr-node 056): written through a node by the platform's
# admin (cluster scope) - a node in platform mode answers CLUSTER INSTALL EXTENSION only once the orchestrator has the
# file in the store, and a set only grows - so the policy's Job, whose extension directory is the store's read-only set,
# loads them FROM platform. A Job is no node: it has no extension sources, and its install would be refused
install_extensions() {
	step "the load's extensions: CLUSTER INSTALL EXTENSION through a node, each in the platform's store when it answers"
	[ -n "$CHECKER" ] || checker_up
	local pod have item name repo version
	pod="$(pods "${GROUPS_[0]}" | head -1)"
	[ -n "$pod" ] || fail "no node of group ${GROUPS_[0]} serves"
	have="$(as admin "$pod" "SELECT coalesce(string_agg(name || ':' || spec['repository'] || ':' || spec['version'], ','), '')
		FROM platform.cluster_items WHERE kind = 'extension'")" || fail "the profile's items could not be read"
	# name:source:version (none: the source's latest). avro before iceberg: iceberg's own load needs it
	for item in postgres_scanner:core: ducklake:core: avro:core: iceberg:core: "mssql:hugr:$LOAD_MSSQL_VERSION"; do
		IFS=: read -r name repo version <<<"$item"
		case ",$have," in
		*",$item,"*) continue ;;
		*",$name:"*) set -- UPDATE ;; # an earlier run's, of another source or version
		*) set -- INSTALL ;;
		esac
		as admin "$pod" "ACL CLUSTER $1 EXTENSION $name ${version:+VERSION '$version' }FROM $repo" >/dev/null ||
			fail "CLUSTER $1 EXTENSION $name $version FROM $repo was refused"
	done
	ok "the load's extensions: postgres_scanner, ducklake, avro, iceberg (core) and mssql $LOAD_MSSQL_VERSION (hugr) in the profile and the store"
}

# cache_reset_items: etl_pg's reset scripts as LOAD_CACHE_RESET says (spec 028) - default drops the load's own (the
# extension's default then applies), configured sets each level with ALTER SOURCE (duckdb-acl spec 218)
cache_reset_items() {
	local level
	case "${LOAD_CACHE_RESET:-default}" in
	default) echo "ACL ADMIN ALTER SOURCE etl_pg DROP CACHE RESET;" ;;
	configured)
		for level in TABLE SCHEMA SOURCE; do
			echo "ACL ADMIN ALTER SOURCE etl_pg SET CACHE RESET $level 'SELECT count(*) FROM postgres_query(\${database}, ''SELECT 1'', clear_catalog_cache := true)';"
		done
		;;
	*) fail "LOAD_CACHE_RESET is default or configured, not ${LOAD_CACHE_RESET}" ;;
	esac
}

install_policy() {
	install_extensions
	step "the load's policy: the sources' secrets, the profile, the roles and groups, the catalogs"
	etl_store
	local s="$SOURCES_NS" mssql_items=""
	cat >"$WORK/load-policy.in.sql" <<SQL
-- the extensions whose secret types the secrets are of, from the platform's store (spec 021): install_extensions put
-- them there - the Job's extension directory is the store's set, read-only
INSTALL postgres_scanner FROM platform; LOAD postgres_scanner FROM platform;
INSTALL ducklake FROM platform; LOAD ducklake FROM platform;
INSTALL mssql FROM platform; LOAD mssql FROM platform;
CREATE OR REPLACE PERSISTENT SECRET load_pg IN owner (TYPE postgres, HOST 'pg.$s.svc', PORT '5432', DATABASE 'northwind',
    USER 'load_reader', PASSWORD '$(secret_value load-pg-reader)');
CREATE OR REPLACE PERSISTENT SECRET load_taxi_meta IN owner (TYPE postgres, HOST 'pg.$s.svc', PORT '5432',
    DATABASE 'taxi_catalog', USER 'ducklake', PASSWORD '$(secret_value load-pg-ducklake)');
CREATE OR REPLACE PERSISTENT SECRET load_taxi IN owner (TYPE ducklake, METADATA_PATH '', DATA_PATH 's3://ducklake/taxi/',
    METADATA_PARAMETERS MAP {'TYPE': 'postgres', 'SECRET': 'load_taxi_meta'});
-- the nodes' S3 secrets, one per bucket of the sources - none for s3://landing/, which only the ETL user reads
CREATE OR REPLACE PERSISTENT SECRET load_s3 IN owner (TYPE s3, KEY_ID '$(secret_value load-s3-key)',
    SECRET '$(secret_value load-s3-secret)', ENDPOINT 's3.$s.svc:9000', URL_STYLE 'path', USE_SSL false, REGION 'us-east-1',
    SCOPE 's3://ducklake/');
CREATE OR REPLACE PERSISTENT SECRET load_s3_warehouse IN owner (TYPE s3, KEY_ID '$(secret_value load-s3-key)',
    SECRET '$(secret_value load-s3-secret)', ENDPOINT 's3.$s.svc:9000', URL_STYLE 'path', USE_SSL false, REGION 'us-east-1',
    SCOPE 's3://warehouse/');
CREATE OR REPLACE PERSISTENT SECRET load_s3_files IN owner (TYPE s3, KEY_ID '$(secret_value load-s3-key)',
    SECRET '$(secret_value load-s3-secret)', ENDPOINT 's3.$s.svc:9000', URL_STYLE 'path', USE_SSL false, REGION 'us-east-1',
    SCOPE 's3://files/');
-- the ETL user's own: the landing bucket, granted to its role only (read in the user's context, spec 207)
CREATE OR REPLACE PERSISTENT SECRET load_etl_landing IN owner (TYPE s3, KEY_ID '$(secret_value load-s3-key)',
    SECRET '$(secret_value load-s3-secret)', ENDPOINT 's3.$s.svc:9000', URL_STYLE 'path', USE_SSL false, REGION 'us-east-1',
    SCOPE 's3://landing/');
CALL owner.grant_secret('load_etl_landing', 'role:load_etl', ['use']);
CREATE OR REPLACE PERSISTENT SECRET load_pg_etl IN owner (TYPE postgres, HOST 'pg.$s.svc', PORT '5432', DATABASE 'etl',
    USER 'etl_writer', PASSWORD '$(secret_value load-pg-etl)');
CREATE OR REPLACE PERSISTENT SECRET load_mssql IN owner (TYPE mssql, HOST 'mssql.$s.svc', PORT 1433,
    DATABASE 'AdventureWorks', USER 'sa', PASSWORD '$(mssql_password)', TRUST_SERVER_CERTIFICATE true);
CALL owner.grant_secret('load_pg', '$NODES_PRINCIPAL', ['use']);
CALL owner.grant_secret('load_taxi_meta', '$NODES_PRINCIPAL', ['use']);
CALL owner.grant_secret('load_taxi', '$NODES_PRINCIPAL', ['use']);
CALL owner.grant_secret('load_s3', '$NODES_PRINCIPAL', ['use']);
CALL owner.grant_secret('load_s3_warehouse', '$NODES_PRINCIPAL', ['use']);
CALL owner.grant_secret('load_s3_files', '$NODES_PRINCIPAL', ['use']);
CALL owner.grant_secret('load_mssql', '$NODES_PRINCIPAL', ['use']);
CALL owner.grant_secret('load_pg_etl', '$NODES_PRINCIPAL', ['use']);
-- the seeder builds the catalogs over the sources: it attaches them itself, with the same secrets
CALL owner.grant_secret('load_pg', 'role:demo_seeder', ['use']);
CALL owner.grant_secret('load_taxi_meta', 'role:demo_seeder', ['use']);
CALL owner.grant_secret('load_taxi', 'role:demo_seeder', ['use']);
CALL owner.grant_secret('load_s3', 'role:demo_seeder', ['use']);
CALL owner.grant_secret('load_s3_warehouse', 'role:demo_seeder', ['use']);
CALL owner.grant_secret('load_s3_files', 'role:demo_seeder', ['use']);
CALL owner.grant_secret('load_mssql', 'role:demo_seeder', ['use']);
CALL owner.grant_secret('load_pg_etl', 'role:demo_seeder', ['use']);
DETACH owner;
ATTACH 'tresor:$TRESOR_HOST' AS owner (SECRET seeder);
INSTALL avro FROM platform; LOAD avro FROM platform; INSTALL iceberg FROM platform; LOAD iceberg FROM platform;
ATTACH '' AS northwind (TYPE postgres, SECRET load_pg);
ATTACH 'load_taxi' AS taxi (TYPE ducklake);
ATTACH '' AS etl_pg (TYPE postgres, SECRET load_pg_etl);
ATTACH '' AS weather (TYPE iceberg, ENDPOINT 'http://iceberg.$s.svc:8181', AUTHORIZATION_TYPE 'none',
    TABLE_RESOLUTION 'eager');
SQL
	if [ "${LOAD_MSSQL:-1}" = 1 ]; then
		echo "ATTACH '' AS adventure (TYPE mssql, SECRET load_mssql);" >>"$WORK/load-policy.in.sql"
		mssql_items="$(
			cat <<SQL
$(once_source adventure '' mssql load_mssql '{}')
ACL ADMIN CREATE VIRTUAL CATALOG IF NOT EXISTS hr COMMENT 'Adventure Works (SQL Server)';
ACL ADMIN CREATE OR REPLACE VIRTUAL TABLE hr.employees AS adventure.HumanResources.Employee;
ACL ADMIN CREATE OR REPLACE VIRTUAL TABLE hr.departments AS adventure.HumanResources.Department;
ACL ADMIN CREATE OR REPLACE VIRTUAL TABLE hr.products AS adventure.Production.Product;
ACL ADMIN CREATE OR REPLACE VIRTUAL TABLE hr.sales_orders AS adventure.Sales.SalesOrderHeader;
ACL ADMIN GRANT CATALOG hr TO ROLE load_reader WITH (select);
ACL ADMIN GRANT TABLE hr.employees TO ROLE load_reader COLUMNS (* EXCLUDE (NationalIDNumber));
ACL ADMIN GRANT CATALOG hr TO ROLE load_other WITH (select);
ACL ADMIN GRANT CATALOG hr TO ROLE platform_admin WITH (select);
SQL
		)"
	fi
	cat >>"$WORK/load-policy.in.sql" <<SQL
-- the catalog by the secret hugr-init made: its password is tresor's only
ATTACH '' AS pg (TYPE postgres, SECRET hugr_policy_catalog);
SELECT acl_use_db('pg', 'acl');
SET GLOBAL acl_allow_anonymous_admin = true;
-- a reader's slice is its token's region: the demo's client reads it as an attribute (acl_claim('region'))
ACL ADMIN ALTER CLIENT demo SET ATTRIBUTES (region = 'region');
ACL ADMIN CREATE ROLE IF NOT EXISTS load_reader;
-- the readers come through every door, SQL Server's clients too (LOAD_TDS): a role enters tds only by its DOORS
ACL ADMIN ALTER ROLE load_reader SET DOORS (flight, quack, tds);
ACL ADMIN CREATE ROLE IF NOT EXISTS load_etl;
ACL ADMIN CREATE ROLE IF NOT EXISTS load_other;
-- spec 028: the administrator of the catalog under load - the policy and cluster bundles (a source attached, a catalog
-- published and granted), reached only through the client's own mapping (duckdb-acl spec 095), its sessions on users
ACL ADMIN CREATE ROLE IF NOT EXISTS load_admin;
ACL ADMIN GRANT ADMIN policy TO ROLE load_admin;
ACL ADMIN GRANT ADMIN cluster TO ROLE load_admin;
ACL ADMIN MAP CLAIM 'load_admin' FROM CLIENT demo TO ROLE load_admin;
-- the groups: users for the people, etl for the service account; a limit each that the load reaches
ACL ADMIN CREATE OR REPLACE RESOURCE GROUP users (max_sessions 400, queue_priority 1) COMMENT 'the load test: people';
ACL ADMIN CREATE OR REPLACE RESOURCE GROUP etl (max_result_rows 2000000, queue_priority 5) COMMENT 'the load test: ETL';
ACL ADMIN GRANT RESOURCE GROUP users TO ROLE load_reader;
ACL ADMIN GRANT RESOURCE GROUP users TO ROLE load_other;
ACL ADMIN GRANT RESOURCE GROUP users TO ROLE load_admin;
ACL ADMIN GRANT RESOURCE GROUP etl TO ROLE load_etl;
ACL ADMIN GRANT RESOURCE GROUP users TO ROLE node_breakglass;
ACL ADMIN GRANT RESOURCE GROUP etl TO ROLE node_breakglass;
-- the profile: the scanners are install_extensions' (above, through a node); the sources; etl attaches the DuckLake and PostgreSQL only, each when a statement first reads it. Each item is written
-- once (CLUSTER … AS a function, when acl_cluster_items() lacks it): a rerun keeps the profile as it is
$(once_source northwind '' postgres load_pg '{}')
$(once_source taxi load_taxi ducklake '' '{}')
-- Iceberg resolved eagerly: a quack client binds every table of its principal at ATTACH, and a lazily resolved
-- Iceberg table's columns are UNKNOWN to it (an older item without it is re-pointed: a drain on the nodes)
SELECT acl_cluster_attach('', 'weather', '', 'iceberg', '',
    '{"ENDPOINT": "http://iceberg.$s.svc:8181", "AUTHORIZATION_TYPE": "none", "TABLE_RESOLUTION": "eager"}', '', '')
    WHERE NOT EXISTS (SELECT 1 FROM acl_cluster_items() WHERE kind = 'source' AND name = 'weather'
                      AND contains(upper(spec::VARCHAR), 'TABLE_RESOLUTION'));
-- the ETL's own OLTP store (its intermediate tables), PostgreSQL: a source of the cluster, in etl's set
$(once_source etl_pg '' postgres load_pg_etl '{}')
-- dbt's DDL in etl_pg reaches the other etl node by acl's resets (duckdb-acl spec 214). LOAD_CACHE_RESET picks how
-- (spec 028): default - PostgreSQL's own (spec 216: that attachment cleared, at every level); configured - the
-- administrator's script per level (spec 218), the same clearing written out
$(cache_reset_items)
-- etl attaches its sources lazily, each when a statement first reads it; a listing wakes none, so its dbt attaches
-- them first (on-run-start: attach_lazy_sources('taxi'), duckdb-acl spec 210)
SELECT acl_cluster_sources('set', 'etl', '["taxi", "northwind", "etl_pg"]', 'true', '')
    WHERE NOT EXISTS (SELECT 1 FROM acl_cluster_items('etl') WHERE kind = 'sources'
                      AND contains(spec::VARCHAR, 'etl_pg')
                      AND json_extract_string(spec::VARCHAR, '$.lazy') = 'true');
-- users' nodes take 60 sessions each: the group grows on its sessions (lib/groups.sh), a laptop's load reaches it
SELECT acl_cluster_setting('set', 'users', 'acl_max_sessions', '60')
    WHERE NOT EXISTS (SELECT 1 FROM acl_cluster_items('users') WHERE kind = 'setting' AND name = 'acl_max_sessions');
-- sales: northwind; a reader sees the orders of its region's countries, a customer's phone masked
ACL ADMIN CREATE VIRTUAL CATALOG IF NOT EXISTS sales COMMENT 'northwind (PostgreSQL)';
ACL ADMIN CREATE OR REPLACE VIRTUAL TABLE sales.orders AS northwind.public.orders;
ACL ADMIN CREATE OR REPLACE VIRTUAL TABLE sales.order_details AS northwind.public.order_details;
ACL ADMIN CREATE OR REPLACE VIRTUAL TABLE sales.customers AS northwind.public.customers;
ACL ADMIN CREATE OR REPLACE VIRTUAL TABLE sales.products AS northwind.public.products;
ACL ADMIN CREATE OR REPLACE VIRTUAL TABLE sales.employees AS northwind.public.employees;
ACL ADMIN GRANT CATALOG sales TO ROLE load_reader WITH (select) MAIN;
ACL ADMIN GRANT TABLE sales.orders TO ROLE load_reader
    RLS ((acl_claim('region') = 'eu') = (ship_country IN ($EU_COUNTRIES)));
ACL ADMIN GRANT TABLE sales.customers TO ROLE load_reader MASK (phone AS '***');
ACL ADMIN GRANT CATALOG sales TO ROLE load_etl WITH (select);
ACL ADMIN GRANT CATALOG sales TO ROLE platform_admin WITH (select);
-- taxi: the DuckLake; a reader sees its region's vendor; etl loads the daily summary (insert, merge, a door's ingest)
ACL ADMIN CREATE VIRTUAL CATALOG IF NOT EXISTS taxi COMMENT 'NYC yellow taxi (DuckLake)';
ACL ADMIN CREATE OR REPLACE VIRTUAL TABLE taxi.trips AS taxi.main.trips;
ACL ADMIN CREATE OR REPLACE VIRTUAL TABLE taxi.zones AS taxi.main.zones;
SQL
	cat >>"$WORK/load-policy.in.sql" <<SQL
CREATE TABLE IF NOT EXISTS taxi.main.daily (day DATE, vendor INTEGER, trips BIGINT, fares DOUBLE);
ACL ADMIN CREATE OR REPLACE VIRTUAL TABLE taxi.daily AS taxi.main.daily PRIMARY KEY (day, vendor);
ACL ADMIN GRANT CATALOG taxi TO ROLE load_reader WITH (select);
ACL ADMIN GRANT TABLE taxi.trips TO ROLE load_reader RLS (VendorID = CASE acl_claim('region') WHEN 'eu' THEN 1 ELSE 2 END);
ACL ADMIN GRANT CATALOG taxi TO ROLE load_etl WITH (select) MAIN;
ACL ADMIN GRANT TABLE taxi.daily TO ROLE load_etl WITH (select, insert, update, delete, merge, ingest);
ACL ADMIN GRANT CATALOG taxi TO ROLE platform_admin WITH (select);
-- the ETL's tables live in the platform too, each schema aliased live in the ETL's main catalog (through quack:
-- remote.<schema>), where load_etl creates and drops its tables (dbt's models): its marts in the DuckLake, its
-- intermediate tables either there or in its OLTP store (PostgreSQL)
CREATE SCHEMA IF NOT EXISTS taxi.marts;
ACL ADMIN CREATE VIRTUAL SCHEMA IF NOT EXISTS taxi.marts AS taxi.marts COMMENT 'the ETL marts (DuckLake)';
ACL ADMIN CREATE VIRTUAL SCHEMA IF NOT EXISTS taxi.staging AS etl_pg.staging COMMENT 'the ETL intermediate tables (PostgreSQL)';
ACL ADMIN GRANT SCHEMA taxi.marts TO ROLE load_etl WITH (select, insert, update, delete, merge, ingest, create, drop);
ACL ADMIN GRANT SCHEMA taxi.staging TO ROLE load_etl WITH (select, insert, update, delete, merge, ingest, create, drop);
ACL ADMIN GRANT SCHEMA taxi.marts TO ROLE load_reader WITH (select);
-- the ETL reads the landing files in its user's own context: the readers granted AS USER (duckdb-acl spec 207)
ACL ADMIN GRANT FUNCTION read_parquet TABLE TO ROLE load_etl AS USER;
ACL ADMIN GRANT FUNCTION read_csv TABLE TO ROLE load_etl AS USER;
-- ... and wakes the lazy sources behind its catalog before dbt looks at it (duckdb-acl spec 210)
ACL ADMIN GRANT FUNCTION attach_lazy_sources TO ROLE load_etl;
-- ... and as an object of the platform: a view reading them in its reader's own context (acl_user_call, spec 207), so a
-- quack client's CREATE TABLE … AS over it is sent whole and computed on the node
ACL ADMIN CREATE OR REPLACE VIRTUAL VIEW taxi.landing_payments
    (payment_id BIGINT, physician_id BIGINT, paid_on DATE, amount DOUBLE, nature VARCHAR)
    AS SELECT * FROM acl_user_call('SELECT payment_id, physician_id, CAST(paid_on AS DATE) AS paid_on, amount, nature
       FROM read_parquet(''s3://landing/payments/*/*.parquet'', hive_partitioning = true)');
-- weather: Iceberg; a reader sees its region's stations
ACL ADMIN CREATE VIRTUAL CATALOG IF NOT EXISTS weather COMMENT 'observations (Iceberg)';
ACL ADMIN CREATE OR REPLACE VIRTUAL TABLE weather.stations AS weather.weather.stations;
ACL ADMIN CREATE OR REPLACE VIRTUAL TABLE weather.observations AS weather.weather.observations
    RLS (region = acl_claim('region'));
ACL ADMIN GRANT CATALOG weather TO ROLE load_reader WITH (select);
ACL ADMIN GRANT CATALOG weather TO ROLE load_other WITH (select) MAIN;
ACL ADMIN GRANT CATALOG weather TO ROLE platform_admin WITH (select);
-- files: payments as parquet in the S3 store, and the JSON service's rates
ACL ADMIN CREATE VIRTUAL CATALOG IF NOT EXISTS files COMMENT 'payments (parquet) and rates (a JSON service)';
ACL ADMIN CREATE OR REPLACE VIRTUAL VIEW files.payments
    AS SELECT * FROM read_parquet('s3://files/payments/*/*.parquet', hive_partitioning = true)
       WHERE region = acl_claim('region');
ACL ADMIN CREATE OR REPLACE VIRTUAL VIEW files.rates (day DATE, currency VARCHAR, rate DOUBLE)
    AS SELECT CAST(day AS DATE) AS day, currency, rate FROM read_json('https://api.$s.svc:8443/rates');
ACL ADMIN GRANT CATALOG files TO ROLE load_reader WITH (select);
ACL ADMIN GRANT CATALOG files TO ROLE platform_admin WITH (select);
$mssql_items
SELECT 'version:' || acl_cluster_version();
SET GLOBAL acl_allow_anonymous_admin = false;
SQL
	# the input's name is never the Job's own: tresor_job writes $WORK/<name>.sql from it
	tresor_job load-policy "$WORK/load-policy.in.sql"
	VERSION="$(sed -n 's/^"\{0,1\}version:\([0-9]*\).*/\1/p' "$WORK/load-policy.log" | tail -1)"
	[ -n "$VERSION" ] || {
		tail -40 "$WORK/load-policy.log" | redact >&2
		fail "the load's policy wrote no profile version"
	}
	local g pod
	for g in "${GROUPS_[@]}"; do
		for pod in $(pods "$g"); do
			eventually 300 "node $pod applies the profile's version $VERSION" lease_is "$pod" profile-applied "$VERSION"
		done
	done
	ok "the load's policy: the sources' secrets, the profile at v$VERSION, the roles, groups and catalogs"
}
