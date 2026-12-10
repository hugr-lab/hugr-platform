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
| PostgreSQL + PostGIS | northwind, sales | `postgres_scanner` |
| SQL Server | AdventureWorks LT | `mssql` |
| DuckLake | NYC yellow taxi (catalog in PostgreSQL, data in MinIO) | `ducklake` + S3 |
| Iceberg | weather observations (Polaris REST catalog, data in MinIO) | `iceberg` + `avro` |
| Files | open-payments (1.3 GB DuckDB), parquet in MinIO | httpfs, S3 |
| HTTP service | a small JSON service in the cluster | `read_json` over https |

- MySQL (hr-crm) is left out: the node ships no MySQL scanner.
- Iceberg needs the `iceberg` and `avro` extensions in the node (duckdb-acl spec 209 tests them under the ACL, then
  hugr-node ships them). The source is added to the run when they are released; until then it is skipped.
- A virtual catalog per subject area over them (`sales`, `hr` from AdventureWorks, `taxi`, `weather`, `payments`), with
  row filters on a claim (region, vendor) so that a principal's slice can be checked.
- Once a user's own secret works through the platform (duckdb-acl spec 207's addendum released, hugr-platform spec 019),
  the HTTP service also serves a per-user credential, read through `acl_user_call`.

### The resource groups

- `users`: the people. `auto`, 1..3 nodes, the default group.
- `etl`: the ETL service account. `auto`, **0..2**: it stays at zero until its first statement, and goes back to zero
  after its sessions end (spec 011). Its sources are the ones it writes and reads (`SET SOURCES`: DuckLake, PostgreSQL).
- The groups' limits (`max_result_rows`, `queue_priority`, `max_sessions`) set so that a limit is reached at least once.

### The clients

All run as pods in a namespace `load`, so the front and the doors are reached as a client in the cluster would reach
them. Each takes its principal's client credentials from a Secret.

- **Flight SQL through the front**: a load generator in Go (`test/load/gen`, arrow-go's Flight SQL client), N virtual
  users per role, each with its own session (a cookie) or none (per call), mixing the query classes below.
- **JDBC**: acl-clients' driver in a small Java worker, M users.
- **quack**: duckdb CLIs attaching through quack's door, K users.
- **A metadata browser**: listings as DBeaver makes them (GetTables with schemas, `information_schema.columns`) every
  few seconds.
- **ETL**: one service account; starts when `etl` is at zero, then loads into DuckLake through Flight bulk ingest
  (append, and `acl.mode=merge` by key) and runs transforms (`INSERT … SELECT` from PostgreSQL into DuckLake).

The query classes, each with an expected answer checked on a sample:

- point reads, aggregations per area, a join across sources (PostgreSQL × DuckLake);
- a long scan stopped by a LIMIT, and one cancelled by the client;
- refusals a principal must get (a column it may not read, another area's catalog).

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
