# Spec 020: the load test - many clients at once, real sources, groups that scale

- **Status**: accepted (2026-12-10)
- **Date**: 2026-12-10

## Summary

A load test on top of the demo: the sources of hugr-lab/examples (PostgreSQL, SQL Server, DuckLake, Iceberg, files,
an HTTP service) attached through the cluster profile; several resource groups, one of which (ETL) scales down to zero;
many clients of every kind at once (Flight SQL through the front, JDBC, quack, a metadata browser, an ETL service).
It proves that the platform keeps its promises under concurrency - grants, row filters, sessions, placement,
autoscaling, the secrets service - and measures what a client sees. It runs locally first (minikube), later on AKS for
numbers.

## Problem

The demo checks every promise once, with one client at a time, over one PostgreSQL table. Nothing shows:

- how the nodes behave when dozens of sessions of different kinds run at once over several real sources;
- how long a client waits when its group is at zero nodes, and whether the group goes back to zero;
- whether a principal still reads only its slice when many principals read at once;
- where the time goes (the rewrite, the source, the stream) and what the secrets service costs per statement.

The owner asked for it on 2026-12-10, with the examples' sources, several resource groups (people, and an ETL service on
nodes that scale to zero, the node's start checked) and local first.

## Design

### Where and how it runs

- `test/load/` in this repository; `test/load/run.sh <minikube | aks> [sources | load | report | all]`. It runs on a
  cluster `test/demo/run.sh <provider> up` made, and reuses the demo's libraries (`k`, `tresor_job`, `as`,
  `via_front`, the run's CA and secrets). The demo's checks are not needed before it.
- **Locally** (minikube on a developer's Mac, arm64): proves behaviour under concurrency and the scale-up from zero.
  The numbers are a laptop's - SQL Server runs under emulation (its image is amd64 only) - and are not a benchmark.
- **AKS** (later, by hand like the demo's AKS run): the same run for numbers.

### The sources (from hugr-lab/examples)

In a namespace `sources`, each made by the run and its credentials put into tresor (granted to the nodes' principal):

| Source | Data | Reached as |
| --- | --- | --- |
| PostgreSQL (`pg.sources.svc`) | northwind (examples' get-started) | `postgres_scanner` |
| SQL Server (`mssql.sources.svc`) | Adventure Works (examples' mssql scripts) | `mssql` (community) |
| DuckLake | NYC yellow taxi, `LOAD_TAXI_MONTHS` months of 2024 from the TLC's files; catalog in PostgreSQL, data in S3 | `ducklake` + S3 |
| Iceberg (`iceberg.sources.svc`, the REST fixture) | weather: 50 stations (the JSON service's), hourly observations | `iceberg` + `avro` |
| Files | payments: 1M rows as parquet in S3, partitioned by month | httpfs, S3 |
| HTTP service (`api.sources.svc`, https) | the stations and daily exchange rates as JSON | `read_json` over https |

- The S3 store is seaweedfs and the Iceberg catalog the REST fixture, as duckdb-acl spec 209 tests them; Polaris and
  MinIO of hugr-lab/examples are left out. examples' 1.3 GB open-payments file is left out for a generated set of the
  same shape. MySQL (hr-crm) is left out: the node ships no MySQL scanner.
- The extensions come from duckdb's repositories (hugr-node spec 054): profile items `CLUSTER INSTALL EXTENSION …
  FROM core`. `mssql` comes from hugr-lab's own repository, by its version (`FROM hugr`, `LOAD_MSSQL_VERSION`); a stand
  that has another one gets it by `CLUSTER UPDATE EXTENSION`.
- Each source's credential is a secret in tresor (granted to the nodes); a source is a profile item that names it - a
  DuckLake by its `ducklake` secret (`ATTACH 'load_taxi' AS taxi (TYPE ducklake)`), Iceberg without credentials (the
  fixture asks none; its data through the S3 secret).
- A virtual catalog per subject area: `sales` (northwind), `hr` (Adventure Works), `taxi`, `weather`, `files`. A
  reader's slice is its token's `region` claim: the orders of its region's countries, the trips of its region's vendor,
  its region's observations and payments; a customer's phone is masked, an employee's national id hidden.
- Once a user's own secret works through the platform (duckdb-acl spec 207's addendum released, hugr-platform spec 019),
  the HTTP service also serves a per-user credential, read through `acl_user_call`.
- SQL Server's image is amd64 only: on an arm64 laptop it runs emulated, and `LOAD_MSSQL=0` leaves it out. It crashed
  there once (SIGSEGV, 2027-01-02) and came back without Adventure Works, so every statement on `hr` was refused: its
  databases are now on a volume of the pod's, and outlive the container.

### The resource groups

- The groups are HugrNodeGroups the run applies (group `a`'s spec with its own identity and scaling); their identities
  and the load's principals are in the demo's realm through two hooks it reads at its up, `HUGR_DEMO_EXTRA_GROUPS` and
  `HUGR_DEMO_EXTRA_PRINCIPALS` (`name:role[,role][:claim=value,…]`). The demo's own groups `a` and `b` stay.
- `users`: the people. `auto`, 1..3 nodes. The autoscaler adds a node when a resource saturates (working memory,
  sessions, quack seats, streams waiting), never on CPU; a laptop's light statements saturate none. So `users` takes
  60 sessions a node (`CLUSTER SET acl_max_sessions = 60 IN GROUP users`), a node is added at 30 % of them for 30 s
  (the readers hold about 22: the cookie users' sessions, a per-call user's only while its call runs), and one goes
  only when the load fits in one node fewer at 25 % - it grows under the load and holds until it ends.
- The generator closes a cookie user's session when it leaves (Flight's `CloseSession`): a node counts it gone at
  once, not at the session's idle expiry - otherwise `etl` waits that long (15 minutes) before its own idle starts.
- `etl`: the ETL service account. `auto`, **0..2**: it stays at zero until its first statement, and goes back to zero
  after its sessions end (spec 011). Its sources are the ones it writes and reads (`SET SOURCES`: DuckLake, PostgreSQL).
- The groups' limits (`max_result_rows`, `queue_priority`, `max_sessions`) set so that a limit is reached at least once.

### The clients

All run as pods in a namespace `load`, so the front and the doors are reached as a client in the cluster would reach
them. Each takes its principal's client credentials from a Secret.

- **Flight SQL through the front**: a load generator in Go (`test/load/gen`, arrow-go's Flight SQL client), N virtual
  users per role, each with its own session (a cookie) or none (per call), mixing the query classes below.
- **JDBC**: acl-clients' driver in a small Java worker, M users.
- **quack**: duckdb CLIs attaching through quack's door, K users - later: a node's doors take the front and the
  operator only (the group's NetworkPolicy), and the front serves Flight; a quack client reaches a node by a
  port-forward.
- **TDS**: go-mssqldb clients in a small Go worker (`test/load/tds`) through the front's TDS door (spec 037), `LOAD_TDS`
  users (4; 0 is none) of one reader, signing in with its token. Its pool resets the connection before each
  statement.
- **A metadata browser**: listings as DBeaver makes them (GetTables with schemas, `information_schema.columns`) every
  few seconds.
- **ETL**: one service account; starts when `etl` is at zero, then loads into DuckLake through Flight bulk ingest
  (append, and `acl.mode=merge` by key) and runs transforms (`INSERT … SELECT` from PostgreSQL into DuckLake). Two ETL
  users merge into one DuckLake table at once: a commit that loses to another is a transaction conflict, which the
  class tries again (`retry_contains`, up to three times, counted in the report) as a job does.

The query classes, each with an expected answer checked on a sample:

- point reads, aggregations per area, a join across sources (PostgreSQL × DuckLake);
- a long scan stopped by a LIMIT, and one cancelled by the client;
- refusals a principal must get (a column it may not read, another area's catalog).

### The ETL (the owner, 2026-12-11)

The ETL is dbt on duckdb, attaching the platform through quack (through the front: the nodes take no client
directly). What it reads and what it writes may all be the platform's, and it may compute on the node:

- **Sources**: the platform's sources (the DuckLake, PostgreSQL), and files dropped into S3 (`s3://landing/`) - read in
  the ETL user's own context: `read_parquet` / `read_csv` granted to the ETL role `AS USER` (duckdb-acl spec 207), the
  user's S3 secret in tresor granted to that role only, the nodes' own S3 secret scoped to the sources' buckets.
- **Intermediate tables**: in the platform - in an OLTP store (the ETL's PostgreSQL database `etl`, schema `staging`,
  a source of the profile) or in the DuckLake.
- **Targets** (the marts): in the DuckLake (`taxi.marts`).
- Each schema is a live alias in the ETL role's main catalog (`taxi.staging`, `taxi.marts`), where the role creates
  and drops tables; through quack they are `remote.staging` / `remote.marts`.
- Two layouts run side by side: intermediate in PostgreSQL and marts in the DuckLake; everything in the DuckLake.
- **The reads and writes stay on the node**, never passing through the client (the owner): every cursor dbt opens
  runs in quack's `CONNECT remote` block (a dbt-duckdb plugin, `configure_cursor`), which sends its statements whole to
  the server - the models' SQL, dbt's DDL (duckdb-acl spec 113) and introspection, in the platform's names
  (`taxi.trips`, `sales.orders`, `taxi.marts.<model>`). An attached catalog without `CONNECT` reads remote tables into
  the client unless a statement's every table is remote (a `CREATE TABLE … AS` over remote tables only is sent whole).
- `etl` keeps its sources lazy (`SET SOURCES … LAZY`); a listing wakes none (duckdb-acl spec 177), so the dbt plugin
  calls `attach_lazy_sources('taxi')` (duckdb-acl spec 210, granted to the ETL role by name) on every cursor, right
  after `CONNECT`. `on-run-start` was too late: dbt lists its relations before its hooks run, and a fresh etl node's
  first run saw none of its tables and failed on "already exists" (2026-12-13).
- The policy catalog's PostgreSQL bounds the platform: every node keeps a pool of connections to it (10-18 at rest,
  more under load - postgres_scanner's pool), beside kista's and tresor's. With six nodes the demo's default
  `max_connections = 100` ran out (`remaining connection slots are reserved`), and a statement whose policy read needed
  a new connection failed - its session could not be prepared, its token not checked (`authentication failed`). The
  demo runs it at 400; an installation sizes it at nodes × pool + the services'.
- dbt's `table` materialization reads `duckdb_indexes()` / `duckdb_constraints()` of the table it replaces; acl
  answers both empty (duckdb-acl spec 113).

### What is measured, and how it passes

- **Per client**: the latency per query class (p50, p95, p99), errors by kind, rows per second, time to the first row.
- **The scale-up from zero**: the time from the ETL's first statement to its first row; the time until `etl` is at zero
  again after the load.
- **The nodes**, through the collector of spec 018: acl's counters and histograms (sessions, `rewrite_us`, streams),
  acl-otel's health, tresor's events; CPU and memory (`kubectl top`); the autoscaler's events.
- A report (`$WORK/load/report.md`): the numbers per run, and the verdicts.

It passes when:

- no client gets an error other than the refusals it must get, and every sampled answer is the principal's slice;
- `etl` starts from zero for its first statement, serves it, and returns to zero after the load;
- `users` grows under the load and shrinks after it, through drains, with no session lost;
- acl-otel reports `healthy` with no export errors, and no secret of the run is in any log or in the collector's files.

The numbers have no threshold locally; on AKS they become the baseline the next runs are compared with.

## The first local runs (2026-12-10, minikube on an arm64 laptop)

What they found, each now in the run:

- A reader's slice is its token's `region`: the demo's client maps no claim by itself - the run gives it
  `ATTRIBUTES (region = 'region')`, or `acl_claim('region')` is NULL and every slice is empty.
- `CLUSTER INSTALL EXTENSION` refuses an extension the profile has, and an `ATTACH` over an alias re-points the
  source: the policy writes each profile item once (the cluster functions under `NOT EXISTS (… acl_cluster_items())`).
- `iceberg` loads only after `avro`: the profile and the loaders install avro first.
- Two ETL users merging into one DuckLake table conflict now and then: retried, as a job does.
- A client that does not close its session holds a node busy until the session's idle expiry (15 minutes): the
  generator closes its cookie sessions, and `etl` is back at zero about 3 minutes after the load.
- The server enforces a call's deadline before the client's own timer fires: a statement is never given the run's
  deadline - the run's end stops the next one.
- Under the load the laptop's CPU saturates and a source's default readiness probe (1 s) drops it from its Service
  (connections refused): the sources' probes are lenient.
- The result: about 58 thousand statements in 5 minutes (40 readers, 2 others, 2 ETL users) answered as their classes
  expect; `etl` from zero to a ready node in about 30 s; `users` from 1 to 2 nodes on its sessions and back. The
  numbers are a laptop's (p95 0.4-1.9 s with every source and both groups on one machine).

## Security

- Every source's credential is in tresor only; the run writes it there through a seeder Job (`tresor_job`), as the demo
  writes `sales`.
- Each client pod holds only its own principal's client secret, mounted from a Secret.
- The report carries numbers and verdicts, never a token or a credential. `check_no_secrets` runs at the end.

## Testing

- The run itself, locally on minikube.
- The load generator's query classes and verdicts are unit tested against a fake Flight SQL server.
- CI: not yet. A short smoke mode (one client of each kind, a minute) on the kind demo is a follow-up.

## Alternatives considered

- **k6, locust, JMeter**: none of them speaks Flight SQL; JMeter's JDBC alone would miss the front's main client.
- **The examples' docker compose, outside Kubernetes**: it would not exercise the front, the groups or the autoscaler.
- **Clients on the developer's machine through port-forwards**: a port-forward is one TCP stream per connection through
  the API server, and would measure itself.

## Follow-ups

- The AKS run and its baseline.
- Iceberg, when the node ships `iceberg` and `avro`.
- A source read with the user's own secret, when the platform's delegation is released.
- A CI smoke mode.
