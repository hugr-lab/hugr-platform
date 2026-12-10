# shellcheck shell=bash
# The load test's clients (spec 020), in the namespace load - reaching the platform as a client in the cluster does,
# through the front: the load generator (test/load/gen, Flight SQL) as a Job - virtual users of the load's principals,
# each class's answer judged. The report: the generator's table and JSON, in $WORK/load/.
LOAD_NS=load
LOAD_DURATION="${LOAD_DURATION:-5m}"
LOAD_READERS="${LOAD_READERS:-8}" # virtual users per region (load-eu, load-us)
LOAD_OTHERS="${LOAD_OTHERS:-2}"   # load-other: the other area's catalog, and its refusals
LOAD_ETLS="${LOAD_ETLS:-2}"       # load-etl: the ETL account, on the group etl (from zero)

# the classes: each one SQL (with {rand:a:b} / {pick:x|y}), a weight, and what its answer must be
workload_json() {
	python3 - "$LOAD_READERS" "$LOAD_OTHERS" "$LOAD_ETLS" "${LOAD_MSSQL:-1}" <<'PY'
import json, sys
readers, others, etls, mssql = int(sys.argv[1]), int(sys.argv[2]), int(sys.argv[3]), sys.argv[4] == "1"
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
secret = lambda p: "/principals/principal-" + p
principals = [
    {"name": "load-eu", "client": "demo-load-eu", "secret_file": secret("load-eu"), "users": readers,
     "session": "cookie", "classes": reader, "think_ms": 200},
    {"name": "load-us", "client": "demo-load-us", "secret_file": secret("load-us"), "users": readers,
     "session": "call", "classes": reader, "think_ms": 200},
    {"name": "load-other", "client": "demo-load-other", "secret_file": secret("load-other"), "users": others,
     "session": "cookie", "classes": other, "think_ms": 500},
    {"name": "load-etl", "client": "demo-load-etl", "secret_file": secret("load-etl"), "users": etls,
     "session": "cookie", "classes": ["etl_merge", "etl_read"], "think_ms": 1000},
]
print(json.dumps({"principals": [p for p in principals if p["users"] > 0], "classes": c}, indent=1))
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

run_load() {
	step "the load: $((LOAD_READERS * 2)) readers, $LOAD_OTHERS others, $LOAD_ETLS ETL users for $LOAD_DURATION, through the front"
	provider_build load-gen "$LOAD/gen"
	namespace "$LOAD_NS"
	local p args=()
	for p in load-eu load-us load-etl load-other; do args+=(--from-file="principal-$p=$WORK/secrets/principal-$p"); done
	k -n "$LOAD_NS" delete secret principals --ignore-not-found >/dev/null
	k -n "$LOAD_NS" create secret generic principals "${args[@]}" >/dev/null || fail "the principals' Secret"
	k -n "$LOAD_NS" delete configmap load --ignore-not-found >/dev/null
	workload_json >"$WORK/workload.json"
	k -n "$LOAD_NS" create configmap load --from-file=workload.json="$WORK/workload.json" \
		--from-file=ca.crt="$WORK/ca.crt" >/dev/null || fail "the workload's ConfigMap"
	k -n "$LOAD_NS" delete job gen --ignore-not-found --wait >/dev/null
	# the groups at rest first: etl at zero (its idle after its last session), users at one
	eventually 900 "the groups at rest before the load (etl 0, users 1)" at_rest
	local began=$SECONDS
	k apply -f - >/dev/null <<YAML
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
                 -ca, /load/ca.crt, -token-url, "https://keycloak.idp.svc:8443/realms/hugr/protocol/openid-connect/token",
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
	# the groups while it runs: users' and etl's replicas every 15 s
	(
		while k -n "$LOAD_NS" get job gen >/dev/null 2>&1 &&
			[ -z "$(k -n "$LOAD_NS" get job gen -o jsonpath='{.status.completionTime}{.status.failed}')" ]; do
			printf '%s users=%s etl=%s\n' "$(date -u +%H:%M:%S)" "$(pods users | wc -l | tr -d ' ')" \
				"$(pods etl | wc -l | tr -d ' ')"
			sleep 15
		done
	) >"$WORK/load/groups-$stamp.log" 2>&1 &
	local watcher=$!
	local deadline=$((SECONDS + $(python3 -c "import re,sys; v=sys.argv[1]; n=int(re.match(r'\d+',v).group()); print(n*{'s':1,'m':60,'h':3600}[v[-1]])" "$LOAD_DURATION") + 600))
	until [ -n "$(k -n "$LOAD_NS" get job gen -o jsonpath='{.status.completionTime}{.status.failed}' 2>/dev/null)" ]; do
		[ "$SECONDS" -lt "$deadline" ] || {
			kill "$watcher" 2>/dev/null || true
			fail "the load's Job did not end"
		}
		sleep 10
	done
	kill "$watcher" 2>/dev/null || true
	local ended=$SECONDS
	k -n "$LOAD_NS" logs job/gen >"$WORK/load/gen-$stamp.log" 2>&1 || true
	# after it: users back to one node, etl back to zero - each through its drain
	local rested="never (within 900 s)"
	! wait_rest 900 || rested="$((SECONDS - ended)) s"
	sed '1,/^---$/d' "$WORK/load/gen-$stamp.log" >"$WORK/load/report-$stamp.json"
	python3 - "$WORK/load/groups-$stamp.log" "$began" "$WORK/load/gen-$stamp.log" "$rested" "$LOAD_DURATION" \
		>"$WORK/load/report-$stamp.md" <<'PY'
import re, sys
groups, began, gen, rested, duration = sys.argv[1:6]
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
print(f"- etl: from zero to a ready node within ~{etl_s} s of the load's start (sampled every 15 s, first at {etl_up})"
      if etl_up else "- etl: never started")
print(f"- users: up to {users_max} node(s) under the load")
print(f"- back at rest (users 1, etl 0) {rested} after the load")
PY
	redact <"$WORK/load/report-$stamp.md"
	echo "  the report: $WORK/load/report-$stamp.md (and .json); the groups every 15 s: $WORK/load/groups-$stamp.log"
	[ -z "$(k -n "$LOAD_NS" get job gen -o jsonpath='{.status.failed}')" ] || fail "the load: statements answered wrong or failed"
	[ "$rested" != "never (within 900 s)" ] || fail "the groups did not come back to rest (users 1, etl 0) after the load"
	ok "the load: every statement answered as its class expects"
}
