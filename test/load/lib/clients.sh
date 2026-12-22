# shellcheck shell=bash
# The load test's clients (spec 020), in the namespace load - reaching the platform as a client in the cluster does,
# through the front: the load generator (test/load/gen, Flight SQL) as a Job - virtual users of the load's principals,
# each class's answer judged. The report: the generator's table and JSON, in $WORK/load/.
LOAD_NS=load
LOAD_DURATION="${LOAD_DURATION:-5m}"
LOAD_READERS="${LOAD_READERS:-8}" # virtual users per region (load-eu, load-us)
LOAD_OTHERS="${LOAD_OTHERS:-2}"   # load-other: the other area's catalog, and its refusals
LOAD_ETLS="${LOAD_ETLS:-0}"       # load-etl over Flight (MERGE, a DoPut by key) - off: the ETL is dbt (LOAD_DBT)
LOAD_DBT="${LOAD_DBT:-2}"         # load-etl's dbt runners: duckdb + quack through the front, on the group etl (from zero)
LOAD_BROWSERS="${LOAD_BROWSERS:-2}" # a metadata browser (load-eu's): listings as DBeaver makes them
LOAD_JDBC="${LOAD_JDBC:-4}"         # acl-clients' JDBC driver (load-us), through the front
LOAD_QUACK="${LOAD_QUACK:-4}"       # duckdb clients attaching quack through the front (load-eu): the nodes stay closed
LOAD_CATALOG="${LOAD_CATALOG:-1}"   # spec 028: the administrator changes the catalog while the load runs (0: off)
LOAD_CATALOG_CYCLE="${LOAD_CATALOG_CYCLE:-30}" # seconds between its cycles
# spec 034: the big catalog (lib/big.sh) read by LOAD_BIG virtual users and changed by three administrators more; the
# first LOAD_QUIET seconds nothing changes, so the report says what the changes cost
LOAD_BIG="${LOAD_BIG:-4}" # 0: the big catalog is not there
LOAD_QUIET="${LOAD_QUIET:-60}"
LOAD_TPCH="${LOAD_TPCH:-2}" # virtual users of TPC-H, once lib/tpch.sh made it
LOAD_BULK="${LOAD_BULK:-$((LOAD_OBJECTS / 40))}" # objects published at once, every ten minutes

# the JDBC and quack clients' classes: name|weight|rows_min|rows_max|sql (-1: no bound)
jdbc_classes() {
	cat <<'TXT'
jdbc_point|4|0|1|SELECT * FROM orders WHERE order_id = {rand:10248:11077}
jdbc_sales_agg|3|1|-1|SELECT ship_country, count(*) FROM orders GROUP BY 1
jdbc_taxi_vendor|2|1|1|SELECT VendorID, count(*) FROM taxi.trips GROUP BY 1
jdbc_weather_day|2|1|25|SELECT station_id, avg(temperature) FROM weather.observations WHERE observed_at::DATE = DATE '2024-01-01' + {rand:0:90} GROUP BY 1
jdbc_payments|1|2|2|SELECT nature, sum(amount) FROM files.payments WHERE month = {rand:1:12} GROUP BY 1
TXT
}
quack_classes() {
	# through quack the principal's main catalog is remote.main, another catalog remote.<catalog>.main
	cat <<'TXT'
quack_point|4|0|1|SELECT * FROM remote.main.orders WHERE order_id = {rand:10248:11077}
quack_sales_agg|3|1|-1|SELECT ship_country, count(*) FROM remote.main.orders GROUP BY 1
quack_taxi_zones|2|1|-1|SELECT z.Borough, count(*) FROM remote.taxi.main.trips t JOIN remote.taxi.main.zones z ON t.PULocationID = z.LocationID GROUP BY 1
quack_weather_day|2|1|25|SELECT station_id, avg(temperature) FROM remote.weather.main.observations WHERE observed_at::DATE = DATE '2024-01-01' + {rand:0:90} GROUP BY 1
quack_payments|1|2|2|SELECT nature, sum(amount) FROM remote.files.main.payments WHERE month = {rand:1:12} GROUP BY 1
TXT
	# a large return: every row of lineitem comes to the client, which only counts what it got
	! tpch_ready || echo "quack_big_return|1|1|1|SELECT count(*), max(l_orderkey), max(l_partkey), max(l_extendedprice), max(l_shipdate), max(l_shipinstruct), max(l_comment) FROM remote.tpch.main.lineitem"
}

# client_job <name> <image> <users> <principal> <door>: a JDBC or quack worker as a Job of the namespace load
client_job() {
	k -n "$LOAD_NS" delete job "$1" --ignore-not-found --wait >/dev/null
	placed <<YAML | k apply -f - >/dev/null
apiVersion: batch/v1
kind: Job
metadata: {name: $1, namespace: $LOAD_NS}
spec:
  backoffLimit: 0
  template:
    spec:
      restartPolicy: Never
      containers:
        - name: $1
          image: $(img "$2")
          imagePullPolicy: $PULL
          env:
            - {name: LOAD_DOOR, value: "$5"}
            - {name: LOAD_CA, value: /load/ca.crt}
            - {name: LOAD_TOKEN_URL, value: "$(load_token_url)"}
            - {name: LOAD_TOKEN_SCOPE, value: "$(load_token_scope)"}
            - {name: LOAD_CLIENT, value: "$(principal_id "$4")"}
            - {name: LOAD_SECRET_FILE, value: "/principals/principal-$4"}
            - {name: LOAD_USERS, value: "$3"}
            - {name: LOAD_SECONDS, value: "$LOAD_SECONDS"}
            - {name: LOAD_CLASSES, value: "/load/$1-classes.txt"}
            - {name: LOAD_PROBE, value: "${LOAD_PROBE:-0}"}
          resources: {requests: {cpu: 250m, memory: 512Mi}, limits: {memory: 2Gi}}
          volumeMounts:
            - {name: load, mountPath: /load, readOnly: true}
            - {name: principals, mountPath: /principals, readOnly: true}
      volumes:
        - {name: load, configMap: {name: load}}
        - {name: principals, secret: {secretName: principals}}
YAML
}
job_done() { [ -n "$(k -n "$LOAD_NS" get job "$1" -o jsonpath='{.status.completionTime}{.status.failed}' 2>/dev/null)" ]; }

# the classes: each one SQL (with {rand:a:b} / {pick:x|y}), a weight, and what its answer must be
workload_json() {
	python3 - "$LOAD_READERS" "$LOAD_OTHERS" "$LOAD_ETLS" "${LOAD_MSSQL:-1}" "$LOAD_BROWSERS" "$LOAD_CATALOG" \
		"$LOAD_CATALOG_CYCLE" "$EU_COUNTRIES" "$(load_ids)" "$LOAD_BIG" "$LOAD_QUIET" "$LOAD_BULK" "$BIG_TABLES" "$BIG_VIEWS" \
		"$BIG_FUNCTIONS" "$BIG_SCHEMAS" "$LOAD_ROLES" "$BIG_HELD" "$LOAD_TPCH" \
		"$(! tpch_ready || paste -d"|" <(tpch_answers) <(cut -d"|" -f2- "$WORK/load/tpch-answers.txt"))" <<'PY' | region_sql
import json, sys
readers, others, etls, mssql = int(sys.argv[1]), int(sys.argv[2]), int(sys.argv[3]), sys.argv[4] == "1"
browsers = int(sys.argv[5])
catalog, cycle, eu = sys.argv[6] == "1", int(sys.argv[7]), sys.argv[8]
big, quiet, bulk, tables, views, functions, schemas, roles, held = (int(a) for a in sys.argv[10:19])
tpch, answers = int(sys.argv[19]), sys.argv[20]
ids = dict(pair.split("=") for pair in sys.argv[9].split())
c = {
    # sales (northwind, PostgreSQL): a point read, an aggregate, a join; the slice is the region's countries
    "sales_point": {"sql": "SELECT * FROM orders WHERE order_id = {rand:10248:11077}", "weight": 6, "rows_max": 1},
    "sales_agg": {"sql": "SELECT ship_country, count(*) AS orders, sum(freight) AS freight FROM orders GROUP BY 1",
                  "weight": 4, "rows_min": 1},
    "sales_join": {"sql": "SELECT c.company_name, count(*) AS n FROM orders o JOIN customers c USING (customer_id) "
                          "GROUP BY 1 ORDER BY 2 DESC LIMIT 10", "weight": 3, "rows_min": 1, "rows_max": 10},
    "sales_masked": {"sql": "SELECT count(*) FROM customers WHERE phone <> '***'", "weight": 1, "rows_min": 1,
                     "rows_max": 1},
    # taxi (DuckLake): aggregates per zone, a join of its tables, a long scan stopped by a LIMIT, one the client cancels
    "taxi_zones": {"sql": "SELECT z.Borough, count(*) AS trips, avg(t.fare_amount) AS fare FROM taxi.trips t "
                          "JOIN taxi.zones z ON t.PULocationID = z.LocationID GROUP BY 1", "weight": 3, "rows_min": 1},
    "taxi_vendor": {"sql": "SELECT VendorID, count(*) FROM taxi.trips GROUP BY 1", "weight": 2, "rows_min": 1,
                    "rows_max": 1},
    "taxi_limit": {"sql": "SELECT * FROM taxi.trips WHERE trip_distance > {rand:1:20} LIMIT 1000", "weight": 2,
                   "rows_min": 1, "rows_max": 1000},
    "taxi_cancel": {"sql": "SELECT * FROM taxi.trips", "weight": 1, "cancel_after_first": True},
    # weather (Iceberg): the region's observations
    "weather_day": {"sql": "SELECT station_id, avg(temperature) FROM weather.observations "
                           "WHERE observed_at::DATE = DATE '2024-01-01' + {rand:0:90} GROUP BY 1", "weight": 3,
                    "rows_min": 1, "rows_max": 25},
    # files: payments (parquet in S3) by month, the rates (a JSON service), and a join across sources (S3 x Iceberg)
    # a region holds two of the four natures (both are made from the payment's id's parity)
    "payments_month": {"sql": "SELECT nature, sum(amount) FROM files.payments WHERE month = {rand:1:12} GROUP BY 1",
                       "weight": 2, "rows_min": 2, "rows_max": 2},
    "rates": {"sql": "SELECT currency, avg(rate) FROM files.rates GROUP BY 1", "weight": 1, "rows_min": 3, "rows_max": 3},
    "cross_source": {"sql": "SELECT s.name, sum(p.amount) AS paid FROM files.payments p JOIN weather.stations s "
                            "ON p.physician_id % 50 + 1 = s.station_id WHERE p.month = {rand:1:12} "
                            "GROUP BY 1 ORDER BY 2 DESC LIMIT 5", "weight": 1, "rows_min": 1, "rows_max": 5},
    # the refusals a reader must get: another area's catalog is not its own
    "refused_etl_table": {"sql": "INSERT INTO taxi.daily VALUES (DATE '2024-01-01', 1, 1, 1.0)", "weight": 1,
                          "error_contains": "daily"},
    # load-other: the weather is its own, the sales are not
    "other_weather": {"sql": "SELECT count(*) FROM observations", "weight": 3, "rows_min": 1, "rows_max": 1},
    "refused_sales": {"sql": "SELECT * FROM sales.orders LIMIT 1", "weight": 1, "error_contains": "sales"},
    # load-etl: the daily summary of a day, merged by its key; a read of it
    "etl_merge": {"sql": "MERGE INTO taxi.daily d USING (SELECT CAST(tpep_pickup_datetime AS DATE) AS day, VendorID AS vendor, "
                         "count(*) AS trips, sum(fare_amount) AS fares FROM taxi.trips "
                         "WHERE CAST(tpep_pickup_datetime AS DATE) = DATE '2024-01-01' + {rand:0:58} GROUP BY 1, 2) s "
                         "ON d.day = s.day AND d.vendor = s.vendor "
                         "WHEN MATCHED THEN UPDATE SET trips = s.trips, fares = s.fares "
                         "WHEN NOT MATCHED THEN INSERT VALUES (s.day, s.vendor, s.trips, s.fares)", "weight": 3,
                  # two ETL users write one DuckLake table: a commit that loses to another is tried again, as a job does
                  "retry_contains": "Transaction conflict"},
    "etl_read": {"sql": "SELECT count(*) FROM daily", "weight": 2, "rows_min": 1, "rows_max": 1},
    # load-etl: a stream merged by the daily summary's key (Flight's DoPut, acl.mode merge) - the answer is the rows it
    # affected; a key twice in one stream takes its last row
    "etl_ingest": {"kind": "ingest", "weight": 2, "rows_min": 1, "retry_contains": "Transaction conflict",
                   "ingest": {"table": "daily", "rows": 500, "options": {"acl.mode": "merge"},
                              "columns": [{"name": "day", "type": "date", "from": 0, "to": 58},
                                          {"name": "vendor", "type": "int32", "from": 1, "to": 2},
                                          {"name": "trips", "type": "int64", "from": 1, "to": 50000},
                                          {"name": "fares", "type": "float64", "from": 1000, "to": 900000}]}},
    # a metadata browser: the tables with their schemas (GetTables), every column of the catalogs it may read
    "meta_tables": {"kind": "get_tables", "weight": 1, "rows_min": 1},
    "meta_columns": {"sql": "SELECT table_catalog, table_schema, table_name, column_name, data_type "
                            "FROM information_schema.columns", "weight": 1, "rows_min": 1},
}
reader = ["sales_point", "sales_agg", "sales_join", "sales_masked", "taxi_zones", "taxi_vendor", "taxi_limit",
          "taxi_cancel", "weather_day", "payments_month", "rates", "cross_source", "refused_etl_table"]
other = ["other_weather", "refused_sales"]
if mssql:
    c["hr_employees"] = {"sql": "SELECT * FROM hr.employees LIMIT 50", "weight": 2, "rows_min": 1, "rows_max": 50}
    c["hr_orders"] = {"sql": "SELECT TerritoryID, count(*), sum(TotalDue) FROM hr.sales_orders GROUP BY 1",
                      "weight": 1, "rows_min": 1}
    c["refused_column"] = {"sql": "SELECT NationalIDNumber FROM hr.employees", "weight": 1,
                           "error_contains": "NationalIDNumber"}
    reader += ["hr_employees", "hr_orders", "refused_column"]
    other += ["hr_employees"]
table = f"big.{{object:t:{tables}:{schemas}}}"
if big:
    # the big catalog, an object at random - most of them cold: every table has 20 rows of ten tenants; load-eu's ten
    # roles and load-person's forty read them all, load-other's one its tenant's two
    c |= {
        "big_table": {"sql": f"SELECT id, tenant FROM {table}", "weight": 5, "rows_min": 20, "rows_max": 20},
        "big_view": {"sql": f"SELECT id, tenant FROM big.{{object:v:{views}:{schemas}}}", "weight": 3, "rows_min": 20,
                     "rows_max": 20},
        "big_function": {"sql": f"SELECT * FROM big.{{object:f:{functions}:{schemas}}}(11)", "weight": 2, "rows_min": 1,
                         "rows_max": 10},
        "big_join": {"sql": f"SELECT a.tenant, count(*) FROM {table} a JOIN {table} b USING (id) GROUP BY 1", "weight": 1,
                     "rows_min": 10, "rows_max": 10},
        "big_other": {"sql": f"SELECT id FROM {table}", "weight": 3, "rows_min": 2, "rows_max": 2},
        # its listings, as a tool opens it: whole, a schema, a table's columns, the functions
        "big_list": {"sql": "SELECT table_schema, table_name FROM information_schema.tables WHERE table_catalog = 'big'",
                     "weight": 1, "rows_min": tables + views},
        "big_list_schema": {"sql": "SELECT table_name FROM information_schema.tables WHERE table_catalog = 'big' "
                                   "AND table_schema = 's007'", "weight": 3, "rows_min": (tables + views) // schemas},
        "big_list_columns": {"sql": "SELECT column_name FROM information_schema.columns WHERE table_catalog = 'big' "
                                    "AND table_schema = 's007' AND table_name = 't00007'", "weight": 3, "rows_min": 4},
        "big_list_functions": {"sql": "SELECT function_name FROM duckdb_functions() WHERE database_name = 'big'",
                               "weight": 1, "rows_min": functions},
    }
    other += ["big_other"]
heavy = []
for line in answers.splitlines():
    # name|sql|the loader's answer - the SQL's own || are no fields' ends
    name, rest = line.split("|", 1)
    sql, expected = rest.rsplit("|", 1)
    c[name] = {"sql": sql.replace("pgh.", "tpch_oltp.").replace("lake.", "tpch."), "weight": 2, "expect": expected}
    heavy.append(name)
if heavy:
    c |= {
        "tpch_pricing": {"sql": "SELECT l_returnflag, l_linestatus, sum(l_quantity), avg(l_discount), count(*) FROM tpch.lineitem "
                                "WHERE l_shipdate <= DATE '1998-09-02' GROUP BY 1, 2", "weight": 1, "rows_min": 4, "rows_max": 4},
        "tpch_month": {"sql": "SELECT l_shipmode, count(*), sum(l_extendedprice) FROM tpch.lineitem WHERE l_shipdate >= DATE "
                              "'199{rand:3:7}-{pick:01|04|07|10}-01' AND l_shipdate < DATE '1998-01-01' GROUP BY 1",
                       "weight": 3, "rows_min": 7, "rows_max": 7},
        "tpch_cancel": {"sql": "SELECT * FROM tpch.lineitem", "weight": 1, "cancel_after_first": True},
        "tpch_limit": {"sql": "SELECT * FROM tpch.lineitem WHERE l_quantity > {rand:1:40} LIMIT 5000", "weight": 2,
                       "rows_min": 5000, "rows_max": 5000},
        # larger than a node's memory at scale 100: spilled, or refused by a limit - never the node's end
        "tpch_spill_sort": {"sql": "SELECT count(*) FROM (SELECT row_number() OVER (ORDER BY l_comment, l_orderkey) AS n "
                                   "FROM tpch.lineitem) WHERE n % 1000 = 0", "weight": 1, "rows_min": 1, "may_refuse": "emory"},
        "tpch_spill_agg": {"sql": "SELECT count(*) FROM (SELECT l_orderkey, l_partkey, sum(l_quantity) FROM tpch.lineitem "
                                  "GROUP BY 1, 2)", "weight": 1, "rows_min": 1, "may_refuse": "emory"},
    }
    heavy += ["tpch_pricing", "tpch_month", "tpch_cancel", "tpch_limit", "tpch_spill_sort", "tpch_spill_agg"]
secret = lambda p: "/principals/principal-" + p
principals = [
    {"name": "load-eu", "client": "demo-load-eu", "secret_file": secret("load-eu"), "users": readers,
     "session": "cookie", "classes": reader, "think_ms": 200},
    {"name": "load-us", "client": "demo-load-us", "secret_file": secret("load-us"), "users": readers,
     "session": "call", "classes": reader, "think_ms": 200},
    {"name": "load-other", "client": "demo-load-other", "secret_file": secret("load-other"), "users": others,
     "session": "cookie", "classes": other, "think_ms": 500},
    {"name": "load-etl", "client": "demo-load-etl", "secret_file": secret("load-etl"), "users": etls,
     "session": "cookie", "classes": ["etl_merge", "etl_ingest", "etl_read"], "think_ms": 1000},
    {"name": "load-eu-browser", "client": "demo-load-eu", "secret_file": secret("load-eu"), "users": browsers,
     "session": "cookie", "classes": ["meta_tables", "meta_columns"], "think_ms": 3000},
    {"name": "load-eu-big", "client": "demo-load-eu", "secret_file": secret("load-eu"), "users": big, "session": "cookie",
     "classes": ["big_table", "big_view", "big_function", "big_join"], "think_ms": 200},
    {"name": "load-person-big", "client": "demo-load-person", "secret_file": secret("load-person"), "users": big,
     "session": "cookie", "classes": ["big_table", "big_view", "big_function", "big_join"], "think_ms": 200},
    {"name": "load-us-tpch", "client": "demo-load-us", "secret_file": secret("load-us"), "users": tpch if heavy else 0,
     "session": "cookie", "classes": heavy, "think_ms": 1000},
    {"name": "load-person-lists", "client": "demo-load-person", "secret_file": secret("load-person"),
     "users": min(big, 2), "session": "cookie",
     "classes": ["big_list", "big_list_schema", "big_list_columns", "big_list_functions"], "think_ms": 2000},
]
workload = {"principals": [p for p in principals if p["users"] > 0], "classes": c}
if catalog:
    # spec 028: each cycle a source (northwind again, under a new alias), a catalog over it with the region's row
    # filter and the phone's mask - the object grants before the catalog grant, so no reader ever reads it unfiltered
    rls = "(acl_claim('region') = 'eu') = (ship_country IN (" + eu + "))"
    workload["catalog"] = {
        "admin": {"name": "load-admin", "client": "demo-load-admin", "secret_file": secret("load-admin")},
        "reader": {"name": "load-eu", "client": "demo-load-eu", "secret_file": secret("load-eu")},
        "cycle_s": cycle, "visible_s": 30, "visible_tries": 5, "keep": 2,
        "publish": [
            "CLUSTER ATTACH '' AS dynsrc{i} (TYPE postgres, SECRET load_pg) IN GROUP users COMMENT 'spec 028'",
            "CREATE VIRTUAL CATALOG dyn{i} COMMENT 'spec 028: cycle {i}'",
            "CREATE VIRTUAL TABLE dyn{i}.orders AS dynsrc{i}.public.orders",
            "CREATE VIRTUAL TABLE dyn{i}.customers AS dynsrc{i}.public.customers",
            "GRANT TABLE dyn{i}.orders TO ROLE load_reader RLS (" + rls + ")",
            "GRANT TABLE dyn{i}.customers TO ROLE load_reader MASK (phone AS '***')",
            "GRANT CATALOG dyn{i} TO ROLE load_reader WITH (select)",
        ],
        # the reader's slice of the new catalog is its slice of sales (the same table, the same filter), every phone
        # masked
        "check": "SELECT (SELECT count(*) FROM dyn{i}.orders) = (SELECT count(*) FROM sales.orders) "
                 "AND (SELECT count(*) FROM dyn{i}.customers WHERE phone IS DISTINCT FROM '***') = 0",
        "expect": "true",
        "revoke": ["REVOKE CATALOG dyn{i} FROM ROLE load_reader"],
        "probe": "SELECT count(*) FROM dyn{i}.orders",
        "drop": ["DROP VIRTUAL CATALOG IF EXISTS dyn{i} CASCADE"],
    }
if catalog and big:
    admin = lambda: {"name": "load-admin", "client": "demo-load-admin", "secret_file": secret("load-admin"), "session": "call"}
    reader_ = lambda: {"name": "load-eu", "client": "demo-load-eu", "secret_file": secret("load-eu")}
    workload["quiet_s"] = quiet
    workload["churn"] = [
        # a grant to a role the readers hold, taken back at once: how long until every node has it, and until none
        # answers by it any more
        {"name": "a held role's grant", "cycle_s": 30, "visible_s": 30, "visible_tries": 5, "stale_s": 5, "immediate": True,
         "publish": ["CREATE VIRTUAL CATALOG IF NOT EXISTS dyn_grant COMMENT 'spec 034'",
                     "CREATE OR REPLACE VIRTUAL TABLE dyn_grant.products AS northwind.public.products",
                     "GRANT CATALOG dyn_grant TO ROLE big_0005 WITH (select)"],
         "check": "SELECT count(*) > 0 FROM dyn_grant.products", "expect": "true",
         "revoke": ["REVOKE CATALOG dyn_grant FROM ROLE big_0005"], "probe": "SELECT count(*) FROM dyn_grant.products"},
        # the grants of roles nobody holds: the clients must not feel them
        {"name": "grants of roles nobody holds", "cycle_ms": 1000,
         "publish": [f"GRANT TABLE {table} TO ROLE big_{{pick:{'|'.join(f'{n:04d}' for n in range(held, roles, max((roles - held) // 100, 1)))}}} "
                     "COLUMNS (id, tenant, c1) MASK (c1 AS NULL)"]},
        {"name": "objects of the big catalog", "cycle_s": 5, "visible_s": 30, "visible_tries": 5, "stale_s": 5,
         "immediate": True,
         "publish": [f"CREATE OR REPLACE VIRTUAL TABLE big.s000.churn{{i}} AS {table.replace('big.', 'big_pg.', 1)} COLUMNS (id, tenant)",
                     "ALTER VIRTUAL TABLE big.s000.churn{i} SET COLUMNS (id, tenant, c1)"],
         "check": "SELECT count(c1) FROM big.s000.churn{i}", "expect": "20",
         "revoke": ["DROP VIRTUAL TABLE big.s000.churn{i}"], "probe": "SELECT count(*) FROM big.s000.churn{i}"},
        {"name": f"{bulk} objects at once", "cycle_s": 600, "visible_s": 60, "visible_tries": 5, "stale_s": 5, "immediate": True,
         "publish": [f"CREATE OR REPLACE VIRTUAL TABLE big.bulk.o{n:04d} AS big_pg.s{n % schemas:03d}.t{n:05d}"
                     for n in range(bulk)],
         "check": "SELECT count(*) FROM information_schema.tables WHERE table_catalog = 'big' AND table_schema = 'bulk'",
         "expect": str(bulk), "revoke": [f"DROP VIRTUAL TABLE big.bulk.o{n:04d}" for n in range(bulk)],
         "probe": "SELECT count(*) FROM big.bulk.o0000"},
    ]
    for cycle_ in workload["churn"]:
        cycle_.update(admin=admin(), reader=reader_())
for p in principals + [cycle_[k] for cycle_ in ([workload["catalog"]] if catalog else []) + workload.get("churn", [])
                       for k in ("admin", "reader")]:
    if p:
        p["client"] = ids[p["client"].removeprefix("demo-")]
print(json.dumps(workload, indent=1))
PY
}

replicas() { k -n hugr get deploy "hugr-node-$1" -o jsonpath='{.spec.replicas}' 2>/dev/null; }
at_rest() { [ "$(replicas etl)" = 0 ] && [ "$(replicas users)" = 1 ] && [ -z "$(pods etl)" ]; }
# wait_rest <seconds>: 0 once the groups are at rest, 1 if not within the time (the report is written either way)
wait_rest() {
	local deadline=$((SECONDS + $1))
	while [ "$SECONDS" -lt "$deadline" ]; do
		at_rest && return 0
		sleep 5
	done
	return 1
}

# collector_counters: the nodes' counters the report compares (spec 028), the collector's last value of each - as
# [instance, metric, attributes, value]; [] when the collector cannot be read
collector_counters() {
	k -n observability exec deploy/otel-collector -c reader -- cat /data/metrics.jsonl 2>/dev/null | python3 -c '
import json, sys
names = {"acl.policy.reloads", "acl.policy.cache_loads", "acl.source.cache_resets", "acl.rewrite.duration_sum",
         "acl.rewrite.duration_count"}
def val(v):
    for k in ("stringValue", "intValue", "doubleValue", "boolValue"):
        if k in v:
            return v[k]
last = {}
for line in sys.stdin:
    try:
        doc = json.loads(line)
    except ValueError:
        continue
    for rm in doc.get("resourceMetrics", []):
        res = {a["key"]: val(a["value"]) for a in rm.get("resource", {}).get("attributes", [])}
        inst = str(res.get("service.instance.id", "?")).split(":")[0]
        for sm in rm.get("scopeMetrics", []):
            for m in sm.get("metrics", []):
                if m["name"] not in names:
                    continue
                for p in m.get("sum", {}).get("dataPoints", []):
                    attrs = json.dumps({a["key"]: val(a["value"]) for a in p.get("attributes", [])}, sort_keys=True)
                    last[(inst, m["name"], attrs)] = float(p.get("asInt", p.get("asDouble", 0)))
print(json.dumps([[i, m, a, v] for (i, m, a), v in last.items()]))
' || echo "[]"
}

# catalog_clean: what an earlier run's catalog administrator left (spec 028) - its catalogs dropped, then its sources
# detached (unused once no catalog reads them: a hot change, no drain), through a users node as load-admin (the demo's
# admin is served by groups a and b: a users node refuses it)
catalog_clean() {
	[ -n "$CHECKER" ] || checker_up
	local pod name names
	pod="$(pods users | head -1)"
	[ -n "$pod" ] || fail "no node of group users serves"
	names="$(as load-admin "$pod" "SELECT catalog FROM platform.catalogs WHERE catalog LIKE 'dyn%'")" ||
		fail "the earlier run's catalogs could not be read: $names"
	for name in $names; do
		as load-admin "$pod" "DROP VIRTUAL CATALOG IF EXISTS $name CASCADE" >/dev/null || fail "the earlier run's catalog $name"
	done
	names="$(as load-admin "$pod" "SELECT name FROM platform.cluster_items WHERE kind = 'source' AND name LIKE 'dynsrc%'")" ||
		fail "the earlier run's sources could not be read: $names"
	for name in $names; do
		as load-admin "$pod" "CLUSTER DETACH $name IN GROUP users" >/dev/null || fail "the earlier run's source $name"
	done
}

# usage: now's CPU (millicores) and memory (MiB) of each pod of the platform and its databases, a line each
usage() {
	local now ns
	now="$(date -u +%H:%M:%S)"
	for ns in hugr db "$SOURCES_NS" "$TRESOR_NS"; do
		k -n "$ns" top pod --no-headers 2>/dev/null | sed "s|^|$now $ns/|"
	done
}

# client_images <directory under test/load>...: the clients' images, side by side - a push waits for the network most of the time
client_images() {
	local dir pids="" bad=""
	for dir in "$@"; do
		(provider_build "load-${dir//\//-}" "$LOAD/$dir") &
		pids="$pids $!"
	done
	for dir in $pids; do wait "$dir" || bad=1; done
	[ -z "$bad" ] || fail "the clients' images"
}

run_load() {
	step "the load for $LOAD_DURATION through the front: Flight $((LOAD_READERS * 2)) readers, $LOAD_OTHERS others, $LOAD_BROWSERS metadata browsers, $LOAD_ETLS ETL users; JDBC $LOAD_JDBC; quack $LOAD_QUACK; dbt $LOAD_DBT"
	local pool jobs="gen jdbc quack dbt" images="gen"
	[ "$LOAD_JDBC" = 0 ] && [[ " $LOAD_POOLS " != *" java "* ]] || images="$images jdbc"
	for pool in $LOAD_POOLS; do
		[ "$pool" = none ] || jobs="$jobs pool-$pool"
		[ "$pool" = none ] || [ "$pool" = java ] || images="$images pool/$pool"
	done
	[ "$LOAD_QUACK" = 0 ] || images="$images quack"
	[ "$LOAD_DBT" = 0 ] || images="$images dbt"
	client_images $images
	LOAD_SECONDS="$(python3 -c "import re,sys; v=sys.argv[1]; print(int(re.match(r'\d+',v).group())*{'s':1,'m':60,'h':3600}[v[-1]])" "$LOAD_DURATION")"
	namespace "$LOAD_NS"
	local p args=()
	for p in load-eu load-us load-etl load-other load-admin load-person pool; do args+=(--from-file="principal-$p=$WORK/secrets/principal-$p"); done
	k -n "$LOAD_NS" delete secret principals --ignore-not-found >/dev/null
	k -n "$LOAD_NS" create secret generic principals "${args[@]}" >/dev/null || fail "the principals' Secret"
	k -n "$LOAD_NS" delete configmap load --ignore-not-found >/dev/null
	workload_json >"$WORK/workload.json"
	jdbc_classes >"$WORK/jdbc-classes.txt"
	quack_classes | grep -E "${LOAD_QUACK_ONLY:-.}" >"$WORK/quack-classes.txt"
	pool_users >"$WORK/pool-users.txt"
	pool_classes >"$WORK/pool-classes.txt"
	people_secret || fail "the people's tokens"
	k -n "$LOAD_NS" create configmap load --from-file=workload.json="$WORK/workload.json" \
		--from-file=ca.crt="$WORK/ca.crt" --from-file=jdbc-classes.txt="$WORK/jdbc-classes.txt" \
		--from-file=quack-classes.txt="$WORK/quack-classes.txt" --from-file=pool-users.txt="$WORK/pool-users.txt" \
		--from-file=pool-classes.txt="$WORK/pool-classes.txt" >/dev/null || fail "the workload's ConfigMap"
	k -n "$LOAD_NS" delete job gen jdbc quack dbt pool-go pool-python pool-java --ignore-not-found --wait >/dev/null
	[ "$LOAD_CATALOG" = 0 ] || catalog_clean
	# the groups at rest first: etl at zero (its idle after its last session), users at one
	eventually 900 "the groups at rest before the load (etl 0, users 1)" at_rest
	collector_counters >"$WORK/load/counters-before.json"
	local began=$SECONDS
	# the JDBC and quack clients start with the generator, through the front like it: a node takes no client directly
	# (its NetworkPolicy opens its doors to the front and the operator only)
	[ "$LOAD_JDBC" = 0 ] || client_job jdbc load-jdbc "$LOAD_JDBC" load-us "hugr-front.hugr.svc:32010"
	[ "$LOAD_QUACK" = 0 ] || client_job quack load-quack "$LOAD_QUACK" load-eu "hugr-front.hugr.svc:9494"
	# the ETL: dbt runners of load-etl, whose quack ATTACH through the front starts etl from zero
	[ "$LOAD_DBT" = 0 ] || client_job dbt load-dbt "$LOAD_DBT" load-etl "hugr-front.hugr.svc:9494"
	for pool in $LOAD_POOLS; do [ "$pool" = none ] || pool_job "$pool"; done
	placed <<YAML | k apply -f - >/dev/null
apiVersion: batch/v1
kind: Job
metadata: {name: gen, namespace: $LOAD_NS}
spec:
  backoffLimit: 0
  template:
    spec:
      restartPolicy: Never
      containers:
        - name: gen
          image: $(img load-gen)
          imagePullPolicy: $PULL
          args: [-workload, /load/workload.json, -node, "hugr-front.hugr.svc:32010", -server-name, hugr-front.hugr.svc,
                 -ca, /load/ca.crt, -token-url, "$(load_token_url)",
                 -token-scope, "$(load_token_scope)",
                 -duration, "$LOAD_DURATION", -timeout, 3m, -out, "-"]
          resources: {requests: {cpu: 500m, memory: 256Mi}, limits: {memory: 1Gi}}
          volumeMounts:
            - {name: load, mountPath: /load, readOnly: true}
            - {name: principals, mountPath: /principals, readOnly: true}
      volumes:
        - {name: load, configMap: {name: load}}
        - {name: principals, secret: {secretName: principals}}
YAML
	mkdir -p "$WORK/load"
	local stamp
	stamp="$(date -u +%Y%m%dT%H%M%SZ)"
	touch "$WORK/load/began-$stamp" # the nodes' logs written from here on are the load's
	# the groups while it runs: users' and etl's replicas every 15 s - and every node's log from its start, a node the
	# load scaled up included (a scaled-down node's log is gone with its pod: an error on it was seen only by a client)
	(
		while k -n "$LOAD_NS" get job gen >/dev/null 2>&1 &&
			[ -z "$(k -n "$LOAD_NS" get job gen -o jsonpath='{.status.completionTime}{.status.failed}')" ]; do
			follow_logs >/dev/null 2>&1 || true
			printf '%s users=%s etl=%s\n' "$(date -u +%H:%M:%S)" "$(pods users | wc -l | tr -d ' ')" \
				"$(pods etl | wc -l | tr -d ' ')"
			usage >>"$WORK/load/usage-$stamp.log" 2>/dev/null || true
			# the people's tokens end within the hour: fresh ones every five minutes
			[ "$((SECONDS / 300))" = "${told:-}" ] || { told=$((SECONDS / 300)) && people_secret; } >&2 || true
			sleep 15
		done
	) >"$WORK/load/groups-$stamp.log" 2>&1 &
	local watcher=$!
	events_start "$WORK/load/events-$stamp.log"
	local deadline=$((SECONDS + $(python3 -c "import re,sys; v=sys.argv[1]; n=int(re.match(r'\d+',v).group()); print(n*{'s':1,'m':60,'h':3600}[v[-1]])" "$LOAD_DURATION") + 600))
	until [ -n "$(k -n "$LOAD_NS" get job gen -o jsonpath='{.status.completionTime}{.status.failed}' 2>/dev/null)" ]; do
		[ "$SECONDS" -lt "$deadline" ] || {
			kill "$watcher" 2>/dev/null || true
			events_stop
			fail "the load's Job did not end"
		}
		sleep 10
	done
	local c
	for c in ${jobs#gen }; do
		[ -z "$(k -n "$LOAD_NS" get job "$c" -o name 2>/dev/null)" ] || eventually 900 "the $c clients end" job_done "$c"
	done
	kill "$watcher" 2>/dev/null || true
	events_stop
	local ended=$SECONDS
	k -n "$LOAD_NS" logs job/gen >"$WORK/load/gen-$stamp.log" 2>&1 || true
	for c in ${jobs#gen }; do
		[ -z "$(k -n "$LOAD_NS" get job "$c" -o name 2>/dev/null)" ] || k -n "$LOAD_NS" logs "job/$c" >"$WORK/load/$c-$stamp.log" 2>&1 || true
	done
	# after it: users back to one node, etl back to zero - each through its drain
	local rested="never (within 900 s)"
	! wait_rest 900 || rested="$((SECONDS - ended)) s"
	# what the nodes' own logs say went wrong while it ran (their stderr: an internal error, an abort), the drains
	# included - a client sees an error's class, never its node or its stack
	find "$WORK/logs" -name 'hugr-node-*.log' -newer "$WORK/load/began-$stamp" 2>/dev/null | sort | while read -r f; do
		grep -H -n -E 'INTERNAL Error|terminate called|what\(\):|Assertion|Abort|FATAL' "$f" 2>/dev/null | head -20
	done | sed "s|$WORK/logs/||" >"$WORK/load/node-errors-$stamp.log" || true
	sed '1,/^---$/d' "$WORK/load/gen-$stamp.log" >"$WORK/load/report-$stamp.json"
	mv "$WORK/load/counters-before.json" "$WORK/load/counters-before-$stamp.json"
	collector_counters >"$WORK/load/counters-after-$stamp.json"
	python3 - "$WORK/load/groups-$stamp.log" "$began" "$WORK/load/gen-$stamp.log" "$rested" "$LOAD_DURATION" \
		"$WORK/load/jdbc-$stamp.log" "$WORK/load/quack-$stamp.log" "$WORK/load/dbt-$stamp.log" \
		"$WORK/load/counters-before-$stamp.json" "$WORK/load/counters-after-$stamp.json" "${LOAD_CACHE_RESET:-default}" \
		"$WORK/load/node-errors-$stamp.log" "$WORK/load" "$stamp" \
		>"$WORK/load/report-$stamp.md" <<'PY'
import json, os, re, sys
groups, began, gen, rested, duration, jdbc, quack, dbt, before, after, reset_mode, node_errors = sys.argv[1:13]
work, stamp = sys.argv[13:15]
lines = [l.split() for l in open(groups) if l.strip()]
def first(name, test):
    for i, l in enumerate(lines):
        v = int(dict(x.split("=") for x in l[1:])[name])
        if test(v):
            return l[0], i * 15
    return None, None
etl_up, etl_s = first("etl", lambda v: v >= 1)
users_max = max((int(dict(x.split("=") for x in l[1:])["users"]) for l in lines), default=0)
table = open(gen).read().split("\n---\n")[0]
print(f"# Load run ({duration})\n")
print("```\n" + table.strip() + "\n```\n")
for name, log in (("JDBC (acl-clients' driver, through the front)", jdbc), ("quack (through the front)", quack),
                  ("ETL: dbt on duckdb, quack through the front", dbt),
                  *((f"a service's pool acting for its users: {p}", f"{work}/pool-{p}-{stamp}.log") for p in ("go", "python", "java"))):
    if os.path.exists(log):
        print(f"{name}:\n\n```\n" + open(log).read().strip() + "\n```\n")
print(f"- etl: from zero to a ready node within ~{etl_s} s of the load's start (sampled every 15 s, first at {etl_up})"
      if etl_up else "- etl: never started")
print(f"- users: up to {users_max} node(s) under the load")
print(f"- back at rest (users 1, etl 0) {rested} after the load")
# spec 028: what the load cost each node, from the collector - the counters' growth over the load
def counters(path):
    try:
        return {(i, m, a): v for i, m, a, v in json.load(open(path))}
    except (OSError, ValueError):
        return {}
b, a = counters(before), counters(after)
grew = {k: v - b.get(k, 0) for k, v in a.items() if v - b.get(k, 0) > 0}
nodes = sorted({k[0] for k in grew if "node-users" in k[0] or "node-etl" in k[0]})
print(f"\nThe nodes during the load (the collector; etl_pg's cache reset: {reset_mode}):\n\n```")
print(f"{'node':34} {'reloads':>8} {'cache loads':>11} {'rewrite ms':>10}  source resets")
for n in nodes:
    get = lambda m: sum(v for (i, mm, _), v in grew.items() if i == n and mm == m)
    count = get("acl.rewrite.duration_count")
    mean = get("acl.rewrite.duration_sum") / count / 1000 if count else 0  # the histogram is in microseconds
    resets = ", ".join(f"{json.loads(at).get('database')}/{json.loads(at).get('level')} {v:.0f}"
                       for (i, mm, at), v in sorted(grew.items()) if i == n and mm == "acl.source.cache_resets")
    print(f"{n:34} {get('acl.policy.reloads'):8.0f} {get('acl.policy.cache_loads'):11.0f} {mean:10.2f}  {resets or '-'}")
print("```" if nodes else "(no counters: the collector was not read)\n```")
usage = {}
try:
    for l in open(f"{work}/usage-{stamp}.log"):
        at, pod, cpu, mem = l.split()[:4]
        usage.setdefault(pod, []).append((int(cpu.rstrip("m")), int(re.match(r"\d+", mem).group())))
except (OSError, ValueError):
    pass
if usage:
    # a leak shows in the last third against the second: the first warms the caches
    print("\nThe pods, sampled every 15 s or more (CPU in millicores, memory in MiB):\n\n```")
    print(f"{'pod':52} {'cpu mean':>8} {'max':>6} {'mem max':>8} {'2nd third':>9} {'3rd':>6}")
    for pod, seen in sorted(usage.items()):
        third = max(1, len(seen) // 3)
        mean = lambda part, i: sum(x[i] for x in part) / len(part) if part else 0
        if len(seen) > 2 and mean(seen, 0) >= 5:
            print(f"{pod[:52]:52} {mean(seen, 0):8.0f} {max(x[0] for x in seen):6} {max(x[1] for x in seen):8} "
                  f"{mean(seen[third:2 * third], 1):9.0f} {mean(seen[2 * third:], 1):6.0f}")
    print("```")
happened = open(f"{work}/events-{stamp}.log").read().strip()
if happened:
    print("\nWhat happened while it ran:\n\n```\n" + happened + "\n```")
errors = open(node_errors).read().strip() if os.path.exists(node_errors) else ""
print("\nThe nodes' logs: " + ("an internal error or an abort while the load ran:\n\n```\n" + errors + "\n```"
                               if errors else "no internal error, no abort"))
PY
	redact <"$WORK/load/report-$stamp.md"
	echo "  the report: $WORK/load/report-$stamp.md (and .json); the groups every 15 s: $WORK/load/groups-$stamp.log"
	for c in $jobs; do
		[ -z "$(k -n "$LOAD_NS" get job "$c" -o jsonpath='{.status.failed}' 2>/dev/null)" ] ||
			fail "the load: $c's statements answered wrong or failed"
	done
	[ "$rested" != "never (within 900 s)" ] || fail "the groups did not come back to rest (users 1, etl 0) after the load"
	ok "the load: every statement answered as its class expects"
}
