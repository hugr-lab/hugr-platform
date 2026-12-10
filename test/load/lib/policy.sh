# shellcheck shell=bash
# The load test's policy (spec 020), written as the demo's seed writes its own - one Job on the node's image, as the
# seeder (tresor's administrator) and the database's operator (an anonymous administrator in the Job's own process):
#   - the sources' secrets in tresor, granted to the nodes;
#   - the profile: the scanners from duckdb's repositories (spec 054), the sources, etl's own source set;
#   - the roles load_reader (the people: a slice by their token's region) and load_etl, the resource groups users and
#     etl with their limits, bound to them;
#   - the virtual catalogs over the sources: sales (northwind), hr (Adventure Works), taxi (the DuckLake), weather
#     (Iceberg), files (payments as parquet, the JSON service's rates).
# The principals are the realm's (HUGR_DEMO_EXTRA_PRINCIPALS): load-eu and load-us (load_reader, region eu / us),
# load-etl (load_etl), load-other (load_other: the other area's catalog only - its refusals).
LOAD_PRINCIPALS="load-eu:load_reader:region=eu load-us:load_reader:region=us load-etl:load_etl load-other:load_other"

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

install_policy() {
	step "the load's policy: the sources' secrets, the profile, the roles and groups, the catalogs"
	local s="$SOURCES_NS" mssql_items=""
	cat >"$WORK/load-policy.in.sql" <<SQL
-- the extensions whose secret types the secrets are of, from duckdb's repositories (spec 054)
INSTALL postgres_scanner; LOAD postgres_scanner;
INSTALL ducklake; LOAD ducklake;
INSTALL mssql FROM community; LOAD mssql;
CREATE OR REPLACE PERSISTENT SECRET load_pg IN owner (TYPE postgres, HOST 'pg.$s.svc', PORT '5432', DATABASE 'northwind',
    USER 'load_reader', PASSWORD '$(secret_value load-pg-reader)');
CREATE OR REPLACE PERSISTENT SECRET load_taxi_meta IN owner (TYPE postgres, HOST 'pg.$s.svc', PORT '5432',
    DATABASE 'taxi_catalog', USER 'ducklake', PASSWORD '$(secret_value load-pg-ducklake)');
CREATE OR REPLACE PERSISTENT SECRET load_taxi IN owner (TYPE ducklake, METADATA_PATH '', DATA_PATH 's3://ducklake/taxi/',
    METADATA_PARAMETERS MAP {'TYPE': 'postgres', 'SECRET': 'load_taxi_meta'});
CREATE OR REPLACE PERSISTENT SECRET load_s3 IN owner (TYPE s3, KEY_ID '$(secret_value load-s3-key)',
    SECRET '$(secret_value load-s3-secret)', ENDPOINT 's3.$s.svc:9000', URL_STYLE 'path', USE_SSL false, REGION 'us-east-1');
CREATE OR REPLACE PERSISTENT SECRET load_mssql IN owner (TYPE mssql, HOST 'mssql.$s.svc', PORT 1433,
    DATABASE 'AdventureWorks', USER 'sa', PASSWORD '$(mssql_password)', TRUST_SERVER_CERTIFICATE true);
CALL owner.grant_secret('load_pg', '$NODES_PRINCIPAL', ['use']);
CALL owner.grant_secret('load_taxi_meta', '$NODES_PRINCIPAL', ['use']);
CALL owner.grant_secret('load_taxi', '$NODES_PRINCIPAL', ['use']);
CALL owner.grant_secret('load_s3', '$NODES_PRINCIPAL', ['use']);
CALL owner.grant_secret('load_mssql', '$NODES_PRINCIPAL', ['use']);
-- the seeder builds the catalogs over the sources: it attaches them itself, with the same secrets
CALL owner.grant_secret('load_pg', 'role:demo_seeder', ['use']);
CALL owner.grant_secret('load_taxi_meta', 'role:demo_seeder', ['use']);
CALL owner.grant_secret('load_taxi', 'role:demo_seeder', ['use']);
CALL owner.grant_secret('load_s3', 'role:demo_seeder', ['use']);
CALL owner.grant_secret('load_mssql', 'role:demo_seeder', ['use']);
DETACH owner;
ATTACH 'tresor:$TRESOR_HOST' AS owner (SECRET seeder);
INSTALL avro; LOAD avro; INSTALL iceberg; LOAD iceberg;
ATTACH '' AS northwind (TYPE postgres, SECRET load_pg);
ATTACH 'load_taxi' AS taxi (TYPE ducklake);
ATTACH '' AS weather (TYPE iceberg, ENDPOINT 'http://iceberg.$s.svc:8181', AUTHORIZATION_TYPE 'none');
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
ACL ADMIN CREATE ROLE IF NOT EXISTS load_etl;
ACL ADMIN CREATE ROLE IF NOT EXISTS load_other;
-- the groups: users for the people, etl for the service account; a limit each that the load reaches
ACL ADMIN CREATE OR REPLACE RESOURCE GROUP users (max_sessions 400, queue_priority 1) COMMENT 'the load test: people';
ACL ADMIN CREATE OR REPLACE RESOURCE GROUP etl (max_result_rows 2000000, queue_priority 5) COMMENT 'the load test: ETL';
ACL ADMIN GRANT RESOURCE GROUP users TO ROLE load_reader;
ACL ADMIN GRANT RESOURCE GROUP users TO ROLE load_other;
ACL ADMIN GRANT RESOURCE GROUP etl TO ROLE load_etl;
ACL ADMIN GRANT RESOURCE GROUP users TO ROLE node_breakglass;
ACL ADMIN GRANT RESOURCE GROUP etl TO ROLE node_breakglass;
-- the profile: the scanners from duckdb's repositories (avro before iceberg: iceberg's own load needs it), the
-- sources; etl attaches the DuckLake and PostgreSQL only, each when a statement first reads it. Each item is written
-- once (CLUSTER … AS a function, when acl_cluster_items() lacks it): a rerun keeps the profile as it is
$(once_extension postgres_scanner core)
$(once_extension ducklake core)
$(once_extension avro core)
$(once_extension iceberg core)
$(once_extension mssql community)
$(once_source northwind '' postgres load_pg '{}')
$(once_source taxi load_taxi ducklake '' '{}')
$(once_source weather '' iceberg '' "{\"ENDPOINT\": \"http://iceberg.$s.svc:8181\", \"AUTHORIZATION_TYPE\": \"none\"}")
SELECT acl_cluster_sources('set', 'etl', '["taxi", "northwind"]', 'true', '')
    WHERE NOT EXISTS (SELECT 1 FROM acl_cluster_items('etl') WHERE kind = 'sources');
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
