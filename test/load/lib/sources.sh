# shellcheck shell=bash
# The load test's sources (spec 020), in the namespace sources - each made by the run, its data loaded by the run, its
# credentials the run's (in $WORK/secrets, never printed):
#   pg.sources.svc:5432        PostgreSQL: northwind (hugr-lab/examples' get-started), and the DuckLake's catalog
#   s3.sources.svc:9000        an S3 store (seaweedfs): the buckets ducklake, warehouse (Iceberg) and files
#   iceberg.sources.svc:8181   an Iceberg REST catalog over it (the weather observations)
#   mssql.sources.svc:1433     SQL Server: Adventure Works (hugr-lab/examples' mssql) - amd64 only, emulated on arm64
#   api.sources.svc:8443       a small JSON service over https (the run's CA)
# Their readiness probes are lenient: on a laptop the load saturates the CPU, and a probe that times out takes the
# source out of its Service - its clients' connections refused - while it serves.
# The data: northwind and Adventure Works from hugr-lab/examples (pinned), NYC yellow taxi trips from the TLC's own
# files (LOAD_TAXI_MONTHS months of 2024) into the DuckLake, weather and payments made by the loaders.
SOURCES_NS=sources
EXAMPLES_REF="${EXAMPLES_REF:-7a974f2}"
LOAD_TAXI_MONTHS="${LOAD_TAXI_MONTHS:-2}"
PG_IMAGE="${PG_IMAGE:-imresamu/postgis:17-3.5}"
S3_IMAGE="${S3_IMAGE:-chrislusf/seaweedfs:4.47}"
ICEBERG_IMAGE="${ICEBERG_IMAGE:-apache/iceberg-rest-fixture:1.10.1}"
MSSQL_IMAGE="${MSSQL_IMAGE:-mcr.microsoft.com/mssql/server:2022-latest}"
API_IMAGE="${API_IMAGE:-python:3.12-slim}"
AWS_IMAGE="${AWS_IMAGE:-amazon/aws-cli:2.27.0}"

# the passwords of the run: SQL Server's policy wants upper and lower case, a digit and a symbol
mssql_password() { printf 'Lt7!%s' "$(secret_value load-mssql)"; }

examples() { # the hugr-lab/examples checkout at EXAMPLES_REF, in $WORK
	local dir="$WORK/examples"
	if [ "$(git -C "$dir" rev-parse --short HEAD 2>/dev/null)" != "$EXAMPLES_REF" ]; then
		rm -rf "$dir"
		git clone -q https://github.com/hugr-lab/examples "$dir" && git -C "$dir" checkout -q "$EXAMPLES_REF" ||
			fail "hugr-lab/examples at $EXAMPLES_REF"
	fi
	echo "$dir"
}

install_sources() {
	step "the sources: PostgreSQL, an S3 store, an Iceberg catalog, SQL Server, a JSON service (namespace $SOURCES_NS)"
	local ex
	ex="$(examples)"
	namespace "$SOURCES_NS"
	k -n "$SOURCES_NS" delete secret load-credentials --ignore-not-found >/dev/null
	k -n "$SOURCES_NS" create secret generic load-credentials \
		--from-file=pg-admin="$(secret_file load-pg-admin openssl rand -hex 24)" \
		--from-file=pg-reader="$(secret_file load-pg-reader openssl rand -hex 24)" \
		--from-file=pg-ducklake="$(secret_file load-pg-ducklake openssl rand -hex 24)" \
		--from-file=s3-key="$(secret_file load-s3-key openssl rand -hex 12)" \
		--from-file=s3-secret="$(secret_file load-s3-secret openssl rand -hex 24)" \
		--from-literal=mssql-sa="$(mssql_password)" >/dev/null || fail "the sources' credentials"
	k -n "$SOURCES_NS" delete configmap northwind --ignore-not-found >/dev/null
	k -n "$SOURCES_NS" create configmap northwind --from-file=northwind.sql="$ex/examples/get-started/northwind_dump.sql" \
		>/dev/null || fail "the northwind dump"
	k -n "$SOURCES_NS" delete configmap adventureworks --ignore-not-found >/dev/null
	k -n "$SOURCES_NS" create configmap adventureworks --from-file="$ex/examples/mssql/data/schemas" >/dev/null ||
		fail "the Adventure Works scripts"
	ca_cert api api.sources.svc api
	tls_secret "$SOURCES_NS" api-tls api >/dev/null
	k apply -f - >/dev/null <<YAML
apiVersion: v1
kind: ConfigMap
metadata: {name: pg-init, namespace: $SOURCES_NS}
data:
  10-load.sh: |
    #!/bin/bash
    set -euo pipefail
    reader="\$(cat /credentials/pg-reader)"; ducklake="\$(cat /credentials/pg-ducklake)"
    psql -v ON_ERROR_STOP=1 -U postgres <<SQL
    CREATE DATABASE northwind;
    CREATE DATABASE taxi_catalog;
    CREATE USER load_reader PASSWORD '\$reader';
    CREATE USER ducklake PASSWORD '\$ducklake';
    ALTER DATABASE taxi_catalog OWNER TO ducklake;
    SQL
    psql -v ON_ERROR_STOP=1 -q -U postgres -d northwind -f /northwind/northwind.sql >/dev/null
    psql -v ON_ERROR_STOP=1 -U postgres -d northwind \
      -c 'GRANT USAGE ON SCHEMA public TO load_reader; GRANT SELECT ON ALL TABLES IN SCHEMA public TO load_reader;'
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: pg, namespace: $SOURCES_NS}
spec:
  strategy: {type: Recreate}
  selector: {matchLabels: {app: pg}}
  template:
    metadata: {labels: {app: pg}}
    spec:
      containers:
        - name: pg
          image: $PG_IMAGE
          env:
            - name: POSTGRES_PASSWORD
              valueFrom: {secretKeyRef: {name: load-credentials, key: pg-admin}}
          ports: [{containerPort: 5432}]
          readinessProbe: {exec: {command: [pg_isready, -U, postgres, -d, northwind]}, periodSeconds: 5, timeoutSeconds: 10, failureThreshold: 12}
          resources: {requests: {cpu: 100m, memory: 256Mi}, limits: {memory: 1Gi}}
          volumeMounts:
            - {name: init, mountPath: /docker-entrypoint-initdb.d, readOnly: true}
            - {name: northwind, mountPath: /northwind, readOnly: true}
            - {name: credentials, mountPath: /credentials, readOnly: true}
      volumes:
        - {name: init, configMap: {name: pg-init, defaultMode: 0755}}
        - {name: northwind, configMap: {name: northwind}}
        - {name: credentials, secret: {secretName: load-credentials}}
---
apiVersion: v1
kind: Service
metadata: {name: pg, namespace: $SOURCES_NS}
spec: {selector: {app: pg}, ports: [{port: 5432}]}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: s3, namespace: $SOURCES_NS}
spec:
  strategy: {type: Recreate}
  selector: {matchLabels: {app: s3}}
  template:
    metadata: {labels: {app: s3}}
    spec:
      containers:
        - name: s3
          image: $S3_IMAGE
          args: [server, -dir=/data, -s3, -s3.port=9000]
          env:
            - name: AWS_ACCESS_KEY_ID
              valueFrom: {secretKeyRef: {name: load-credentials, key: s3-key}}
            - name: AWS_SECRET_ACCESS_KEY
              valueFrom: {secretKeyRef: {name: load-credentials, key: s3-secret}}
          ports: [{containerPort: 9000}]
          readinessProbe: {tcpSocket: {port: 9000}, periodSeconds: 5, timeoutSeconds: 10, failureThreshold: 12}
          # the nodes' parallel reads (4 threads each, spec 027) took it past 1Gi: OOM-killed mid-load on 2026-12-13
          resources: {requests: {cpu: 100m, memory: 512Mi}, limits: {memory: 3Gi}}
          volumeMounts: [{name: data, mountPath: /data}]
      volumes: [{name: data, emptyDir: {}}]
---
apiVersion: v1
kind: Service
metadata: {name: s3, namespace: $SOURCES_NS}
spec: {selector: {app: s3}, ports: [{port: 9000}]}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: iceberg, namespace: $SOURCES_NS}
spec:
  selector: {matchLabels: {app: iceberg}}
  template:
    metadata: {labels: {app: iceberg}}
    spec:
      containers:
        - name: iceberg
          image: $ICEBERG_IMAGE
          env:
            - name: AWS_ACCESS_KEY_ID
              valueFrom: {secretKeyRef: {name: load-credentials, key: s3-key}}
            - name: AWS_SECRET_ACCESS_KEY
              valueFrom: {secretKeyRef: {name: load-credentials, key: s3-secret}}
            - {name: AWS_REGION, value: us-east-1}
            - {name: CATALOG_WAREHOUSE, value: "s3://warehouse/"}
            - {name: CATALOG_IO__IMPL, value: org.apache.iceberg.aws.s3.S3FileIO}
            - {name: CATALOG_S3_ENDPOINT, value: "http://s3.$SOURCES_NS.svc:9000"}
            - {name: CATALOG_S3_PATH__STYLE__ACCESS, value: "true"}
          ports: [{containerPort: 8181}]
          readinessProbe: {httpGet: {path: /v1/config, port: 8181}, periodSeconds: 5, timeoutSeconds: 10, failureThreshold: 12}
          resources: {requests: {cpu: 100m, memory: 384Mi}, limits: {memory: 1Gi}}
---
apiVersion: v1
kind: Service
metadata: {name: iceberg, namespace: $SOURCES_NS}
spec: {selector: {app: iceberg}, ports: [{port: 8181}]}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: api, namespace: $SOURCES_NS}
data:
  api.py: |
    # a small JSON service: /stations (the weather stations), /rates (exchange rates by day)
    import datetime, http.server, json, random, ssl
    random.seed(20)
    regions = ["eu", "us"]
    stations = [{"station_id": i, "name": f"station {i}", "region": regions[i % 2],
                 "lat": round(random.uniform(30, 60), 4), "lon": round(random.uniform(-120, 30), 4)} for i in range(1, 51)]
    day0 = datetime.date(2024, 1, 1)
    rates = [{"day": str(day0 + datetime.timedelta(days=d)), "currency": c, "rate": round(random.uniform(0.8, 1.3), 4)}
             for d in range(366) for c in ["EUR", "GBP", "JPY"]]
    bodies = {"/stations": json.dumps(stations).encode(), "/rates": json.dumps(rates).encode()}
    class Handler(http.server.BaseHTTPRequestHandler):
        def do_GET(self):
            body = bodies.get(self.path.split("?")[0])
            self.send_response(200 if body else 404)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body or b"")))
            self.end_headers()
            self.wfile.write(body or b"")
        def log_message(self, *args): pass
    server = http.server.ThreadingHTTPServer(("0.0.0.0", 8443), Handler)
    ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER); ctx.load_cert_chain("/tls/tls.crt", "/tls/tls.key")
    server.socket = ctx.wrap_socket(server.socket, server_side=True)
    server.serve_forever()
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: api, namespace: $SOURCES_NS}
spec:
  selector: {matchLabels: {app: api}}
  template:
    metadata: {labels: {app: api}}
    spec:
      containers:
        - name: api
          image: $API_IMAGE
          command: [python3, /app/api.py]
          ports: [{containerPort: 8443}]
          readinessProbe: {tcpSocket: {port: 8443}, periodSeconds: 5, timeoutSeconds: 10, failureThreshold: 12}
          resources: {requests: {cpu: 50m, memory: 64Mi}, limits: {memory: 256Mi}}
          volumeMounts:
            - {name: app, mountPath: /app, readOnly: true}
            - {name: tls, mountPath: /tls, readOnly: true}
      volumes:
        - {name: app, configMap: {name: api}}
        - {name: tls, secret: {secretName: api-tls}}
---
apiVersion: v1
kind: Service
metadata: {name: api, namespace: $SOURCES_NS}
spec: {selector: {app: api}, ports: [{port: 8443}]}
YAML
	if [ "${LOAD_MSSQL:-1}" = 1 ]; then
		k apply -f - >/dev/null <<YAML
apiVersion: apps/v1
kind: Deployment
metadata: {name: mssql, namespace: $SOURCES_NS}
spec:
  strategy: {type: Recreate}
  selector: {matchLabels: {app: mssql}}
  template:
    metadata: {labels: {app: mssql}}
    spec:
      # the image's user is mssql (10001); its databases outlive the container: SQL Server, emulated on an arm64
      # machine, may crash, and came back without Adventure Works
      securityContext: {fsGroup: 10001}
      containers:
        - name: mssql
          image: $MSSQL_IMAGE
          env:
            - {name: ACCEPT_EULA, value: "Y"}
            - {name: MSSQL_PID, value: Developer}
            - name: MSSQL_SA_PASSWORD
              valueFrom: {secretKeyRef: {name: load-credentials, key: mssql-sa}}
          ports: [{containerPort: 1433}]
          readinessProbe: {tcpSocket: {port: 1433}, periodSeconds: 5, failureThreshold: 60}
          resources: {requests: {cpu: 250m, memory: 2Gi}, limits: {memory: 3Gi}}
          volumeMounts:
            - {name: data, mountPath: /var/opt/mssql}
            - {name: scripts, mountPath: /scripts, readOnly: true}
            - {name: credentials, mountPath: /credentials, readOnly: true}
      volumes:
        - {name: data, emptyDir: {}}
        - {name: scripts, configMap: {name: adventureworks}}
        - {name: credentials, secret: {secretName: load-credentials}}
---
apiVersion: v1
kind: Service
metadata: {name: mssql, namespace: $SOURCES_NS}
spec: {selector: {app: mssql}, ports: [{port: 1433}]}
YAML
	fi
	local d
	for d in pg s3 iceberg api; do rollout "$SOURCES_NS" "$d" 600s; done
	[ "${LOAD_MSSQL:-1}" != 1 ] || rollout "$SOURCES_NS" mssql 900s
	ok "the sources serve in $SOURCES_NS (SQL Server: $([ "${LOAD_MSSQL:-1}" = 1 ] && echo yes || echo "no - LOAD_MSSQL=0"))"
}

# load_job <name> <sql file>: the SQL in a Job of its own on the node's image - duckdb's CLI, extensions from duckdb's
# repositories; the file carries the run's credentials: it goes into a Secret, removed with the Job's end
load_job() {
	local name="$1" sql="$2"
	k -n "$SOURCES_NS" delete secret "$name" --ignore-not-found >/dev/null
	k -n "$SOURCES_NS" create secret generic "$name" --from-file=job.sql="$sql" >/dev/null
	rm -f "$sql"
	k -n "$SOURCES_NS" delete job "$name" --ignore-not-found --wait >/dev/null
	k apply -f - >/dev/null <<YAML
apiVersion: batch/v1
kind: Job
metadata: {name: $name, namespace: $SOURCES_NS}
spec:
  backoffLimit: 0
  template:
    spec:
      restartPolicy: Never
      securityContext: {runAsNonRoot: true, runAsUser: 10001, fsGroup: 10001}
      containers:
        - name: job
          image: $(img hugr-node)
          imagePullPolicy: $PULL
          command: [/usr/local/bin/duckdb, -bail, -csv, -noheader, -c, .read /job/job.sql]
          resources: {requests: {cpu: 500m, memory: 1Gi}, limits: {memory: 4Gi}}
          volumeMounts:
            - {name: job, mountPath: /job, readOnly: true}
            - {name: ca, mountPath: /etc/load/ca, readOnly: true}
            - {name: home, mountPath: /var/lib/hugr-node}
      volumes:
        - {name: job, secret: {secretName: $name}}
        - {name: ca, secret: {secretName: api-ca}}
        - {name: home, emptyDir: {}}
YAML
	local done=1
	k -n "$SOURCES_NS" wait --for=condition=complete "job/$name" --timeout="${LOAD_JOB_TIMEOUT:-1200s}" >/dev/null 2>&1 ||
		done=""
	k -n "$SOURCES_NS" delete secret "$name" --ignore-not-found >/dev/null
	k -n "$SOURCES_NS" logs "job/$name" >"$WORK/$name.log" 2>&1 || true
	if [ -z "$done" ]; then
		tail -40 "$WORK/$name.log" | redact >&2 || true
		fail "the Job $name did not complete"
	fi
}

# s3_secret_sql <name>: an S3 secret for the store, unscoped (the loaders' own process)
s3_secret_sql() {
	cat <<SQL
CREATE SECRET $1 (TYPE s3, KEY_ID '$(secret_value load-s3-key)', SECRET '$(secret_value load-s3-secret)',
    ENDPOINT 's3.$SOURCES_NS.svc:9000', URL_STYLE 'path', USE_SSL false, REGION 'us-east-1');
SQL
}

load_sources() {
	step "the sources' data: the buckets, the taxi trips into the DuckLake, the weather into Iceberg, payments as files, Adventure Works"
	# the run's CA, for the loader that reads the JSON service
	k -n "$SOURCES_NS" delete secret api-ca --ignore-not-found >/dev/null
	k -n "$SOURCES_NS" create secret generic api-ca --from-file=ca.crt="$WORK/ca.crt" >/dev/null
	# the buckets
	k -n "$SOURCES_NS" delete job s3-buckets --ignore-not-found --wait >/dev/null
	k apply -f - >/dev/null <<YAML
apiVersion: batch/v1
kind: Job
metadata: {name: s3-buckets, namespace: $SOURCES_NS}
spec:
  backoffLimit: 3
  template:
    spec:
      restartPolicy: OnFailure
      containers:
        - name: aws
          image: $AWS_IMAGE
          command: [/bin/sh, -c]
          args:
            - |
              export AWS_ACCESS_KEY_ID="\$(cat /credentials/s3-key)" AWS_SECRET_ACCESS_KEY="\$(cat /credentials/s3-secret)"
              for b in ducklake warehouse files landing; do
                aws --region us-east-1 --endpoint-url http://s3.$SOURCES_NS.svc:9000 s3 mb s3://\$b ||
                  aws --region us-east-1 --endpoint-url http://s3.$SOURCES_NS.svc:9000 s3 ls s3://\$b || exit 1
              done
          volumeMounts: [{name: credentials, mountPath: /credentials, readOnly: true}]
      volumes: [{name: credentials, secret: {secretName: load-credentials}}]
YAML
	k -n "$SOURCES_NS" wait --for=condition=complete job/s3-buckets --timeout=300s >/dev/null 2>&1 || {
		k -n "$SOURCES_NS" logs job/s3-buckets --tail 20 >&2 || true
		fail "the S3 buckets"
	}

	# the DuckLake: its catalog in PostgreSQL, its data in the bucket ducklake; the trips of LOAD_TAXI_MONTHS months
	local m months="" sql="$WORK/load-taxi.sql"
	for m in $(seq 1 "$LOAD_TAXI_MONTHS"); do
		months="$months${months:+, }'https://d37ci6vzurychx.cloudfront.net/trip-data/yellow_tripdata_2024-$(printf %02d "$m").parquet'"
	done
	{
		echo "INSTALL httpfs; LOAD httpfs; INSTALL postgres_scanner; LOAD postgres_scanner; INSTALL ducklake; LOAD ducklake;"
		s3_secret_sql load_s3
		cat <<SQL
ATTACH 'ducklake:postgres:dbname=taxi_catalog host=pg.$SOURCES_NS.svc user=ducklake password=$(secret_value load-pg-ducklake)'
    AS taxi (DATA_PATH 's3://ducklake/taxi/');
CREATE OR REPLACE TABLE taxi.zones AS
    SELECT * FROM read_csv('https://d37ci6vzurychx.cloudfront.net/misc/taxi_zone_lookup.csv');
CREATE OR REPLACE TABLE taxi.trips AS SELECT * FROM read_parquet([$months]);
SELECT 'taxi trips: ' || count(*) FROM taxi.trips;
SQL
	} >"$sql"
	load_job load-taxi "$sql"

	# Iceberg: the weather - 50 stations (the JSON service's), hourly observations of 2024's first quarter
	sql="$WORK/load-weather.sql"
	{
		# avro first: iceberg's own load needs it loaded
		echo "INSTALL httpfs; LOAD httpfs; INSTALL avro; LOAD avro; INSTALL iceberg; LOAD iceberg;"
		echo "SET GLOBAL ca_cert_file = '/etc/load/ca/ca.crt';"
		s3_secret_sql load_s3
		cat <<SQL
ATTACH '' AS ice (TYPE iceberg, ENDPOINT 'http://iceberg.$SOURCES_NS.svc:8181', AUTHORIZATION_TYPE 'none');
CREATE SCHEMA IF NOT EXISTS ice.weather;
DROP TABLE IF EXISTS ice.weather.stations;
DROP TABLE IF EXISTS ice.weather.observations;
-- the Iceberg writer takes CREATE TABLE and INSERT (duckdb-acl spec 209's own forms)
CREATE TABLE ice.weather.stations (station_id INTEGER, name VARCHAR, region VARCHAR, lat DOUBLE, lon DOUBLE);
INSERT INTO ice.weather.stations
    SELECT station_id, name, region, lat, lon FROM read_json('https://api.$SOURCES_NS.svc:8443/stations');
CREATE TABLE ice.weather.observations (station_id INTEGER, region VARCHAR, observed_at TIMESTAMP, temperature DOUBLE,
    humidity DOUBLE);
INSERT INTO ice.weather.observations
    SELECT s.station_id, s.region, TIMESTAMP '2024-01-01' + INTERVAL (h) HOUR,
           round(10 + 15 * sin(h / 24.0 * 6.2832 + s.station_id) + random() * 3, 2), round(random() * 100, 1)
    FROM ice.weather.stations s, range(0, 24 * 91) t(h);
SELECT 'weather observations: ' || count(*) FROM ice.weather.observations;
SQL
	} >"$sql"
	load_job load-weather "$sql"

	# files: payments as parquet in the bucket files, partitioned by month
	sql="$WORK/load-payments.sql"
	{
		echo "INSTALL httpfs; LOAD httpfs;"
		s3_secret_sql load_s3
		cat <<SQL
COPY (SELECT i AS payment_id, (i % 5000) + 1 AS physician_id, CASE i % 2 WHEN 0 THEN 'eu' ELSE 'us' END AS region,
             DATE '2024-01-01' + CAST(i % 366 AS INTEGER) AS paid_on, month(DATE '2024-01-01' + CAST(i % 366 AS INTEGER)) AS month,
             round(random() * 10000, 2) AS amount, ['food', 'travel', 'consulting', 'education'][(i % 4) + 1] AS nature
      FROM range(1000000) t(i))
    TO 's3://files/payments' (FORMAT parquet, PARTITION_BY (month), OVERWRITE_OR_IGNORE);
SELECT 'payments: ' || count(*) FROM read_parquet('s3://files/payments/*/*.parquet');
SQL
	} >"$sql"
	load_job load-payments "$sql"
	load_landing

	if [ "${LOAD_MSSQL:-1}" = 1 ]; then
		# Adventure Works, as the example loads it: its scripts in order, in the container's own sqlcmd
		local pod f
		pod="$(k -n "$SOURCES_NS" get pod -l app=mssql -o jsonpath='{.items[0].metadata.name}')"
		eventually 300 "SQL Server answers" k -n "$SOURCES_NS" exec "$pod" -- sh -c \
			'/opt/mssql-tools18/bin/sqlcmd -C -S localhost -U sa -P "$(cat /credentials/mssql-sa)" -Q "SELECT 1"'
		# made anew: its scripts create what they fill, and a run before this one may have left it
		k -n "$SOURCES_NS" exec "$pod" -- sh -c '/opt/mssql-tools18/bin/sqlcmd -C -b -S localhost -U sa \
			-P "$(cat /credentials/mssql-sa)" -Q "IF DB_ID('"'"'AdventureWorks'"'"') IS NOT NULL BEGIN ALTER DATABASE AdventureWorks SET SINGLE_USER WITH ROLLBACK IMMEDIATE; DROP DATABASE AdventureWorks END; CREATE DATABASE AdventureWorks"' \
			>/dev/null || fail "the database AdventureWorks"
		for f in $(k -n "$SOURCES_NS" exec "$pod" -- ls /scripts | grep '\.sql$' | sort); do
			k -n "$SOURCES_NS" exec "$pod" -- sh -c "/opt/mssql-tools18/bin/sqlcmd -C -b -S localhost -U sa \
				-P \"\$(cat /credentials/mssql-sa)\" -d AdventureWorks -i /scripts/$f" >"$WORK/load-mssql-$f.log" 2>&1 ||
				fail "Adventure Works' $f (its log: $WORK/load-mssql-$f.log)"
		done
	fi
	ok "the sources hold their data: $(grep -h -o 'taxi trips: [0-9]*\|weather observations: [0-9]*\|payments: [0-9]*' \
		"$WORK"/load-taxi.log "$WORK"/load-weather.log "$WORK"/load-payments.log | tr '\n' ';')"
}

# etl_store: the ETL's own OLTP store beside the sources - the database etl of the sources' PostgreSQL, its schema
# staging owned by etl_writer (its password the run's, load-pg-etl) - made or kept as it is
etl_store() {
	local pod
	pod="$(k -n "$SOURCES_NS" get pod -l app=pg -o jsonpath='{.items[0].metadata.name}')"
	k -n "$SOURCES_NS" exec -i "$pod" -- psql -q -v ON_ERROR_STOP=1 -U postgres >/dev/null <<SQL || fail "the ETL's database"
SELECT 'CREATE DATABASE etl' WHERE NOT EXISTS (SELECT 1 FROM pg_database WHERE datname = 'etl')\gexec
SELECT 'CREATE ROLE etl_writer LOGIN' WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'etl_writer')\gexec
ALTER ROLE etl_writer PASSWORD '$(secret_value load-pg-etl)';
ALTER DATABASE etl OWNER TO etl_writer;
\c etl
CREATE SCHEMA IF NOT EXISTS staging AUTHORIZATION etl_writer;
SQL
}

# load_landing: files dropped into s3://landing/ as an upstream system leaves them - a day's payments each - which the
# ETL reads in its user's own context (the nodes hold no secret of the bucket)
load_landing() {
	local sql="$WORK/load-landing.sql"
	{
		echo "INSTALL httpfs; LOAD httpfs;"
		s3_secret_sql load_s3
		cat <<SQL
COPY (SELECT i AS payment_id, (i % 5000) + 1 AS physician_id, DATE '2024-03-01' + CAST(i % 30 AS INTEGER) AS paid_on,
             round(random() * 10000, 2) AS amount, ['food', 'travel', 'consulting', 'education'][(i % 4) + 1] AS nature
      FROM range(300000) t(i))
    TO 's3://landing/payments' (FORMAT parquet, PARTITION_BY (paid_on), OVERWRITE_OR_IGNORE);
SELECT 'landing files: ' || count(*) FROM glob('s3://landing/payments/*/*.parquet');
SQL
	} >"$sql"
	load_job load-landing "$sql"
}
