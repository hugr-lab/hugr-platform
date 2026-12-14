# Spec 028: the load test changes the catalog while it runs

- **Status**: accepted (2026-12-14)
- **Date**: 2026-12-14

## Summary

The load test (spec 020) reads and writes a catalog that stays the same while the load runs. In production an
administrator changes it in the middle of the day: attaches a source, publishes a table over it, grants it, takes it
back. This spec adds an administrator to the load who does exactly that, through the front, while every other client
runs. It also runs dbt's sources under both of acl's cache reset modes: the extension's default, and a reset the
administrator set (duckdb-acl spec 218).

The owner, 2026-12-14: «в нагрузочный тест хотелось бы включить операции с виртуальным каталогом, включая подключение
новых физических источников и создание (и гранты) новых объектов виртуального каталога прямо в процессе нагрузки»;
«включая вариант когда настроена очистка кеша … для источников которые трогаются в dbt».

## Problem

Nothing tests what a policy write does to a node that is serving:

- **Every administrator's write is "anything changed".** Only a principal's DDL record declares what it touched
  (duckdb-acl spec 213), so a `CREATE VIRTUAL TABLE` or a `GRANT` flushes every node's caches. Under load that is a
  wave of cold reads on every node. The size of the wave is not measured.
- **The notice path is untested under load.** A write on one node reaches the others by the orchestrator's relay
  (spec 023, hugr-node 057). How long until a reader on another node sees a new table, and whether any node misses it,
  is not measured.
- **A source attached while the nodes serve** (a hot change of the cluster profile) is untested under load: every node
  of the group attaches it on its own tick, and a statement that reads it may land on a node that has not attached it
  yet.
- **The listings** (DBeaver's tables and columns) must stay correct while the catalog changes under them.
- **The cache reset** of the source dbt writes into (`etl_pg`) was set by a binding the load wrote itself. Since
  duckdb-acl spec 216, PostgreSQL's default reset is per attachment, and spec 218 sets one with `ALTER SOURCE`. Both
  should be exercised.

## Design

### The catalog administrator

A new principal of the load, `load-admin` (role `load_admin`: the policy and cluster bundles, mapped by the demo's
client - duckdb-acl spec 095 - and bound to the group `users`), one user in the generator (`test/load/gen`,
`catalog.go`). Every `cycle_s` seconds (default 30, `LOAD_CATALOG_CYCLE`) it runs one cycle through the front, on a
session of its own; `LOAD_CATALOG=0` turns it off.

1. **Attach a source**: `CLUSTER ATTACH '' AS dynsrc<i> (TYPE postgres, SECRET load_pg) IN GROUP users`. That is a
   new attachment of the sources' northwind database, and a hot change on every `users` node - the administrator's
   own node at once, the others at their tick.
2. **Publish over it**: `CREATE VIRTUAL CATALOG dyn<i>`, `CREATE VIRTUAL TABLE dyn<i>.orders AS
   dynsrc<i>.public.orders`, and the same for `customers`.
3. **Grant it**: the region's row filter on `orders` (as `sales.orders` has) and a mask on `customers.phone` first,
   then `GRANT CATALOG dyn<i> TO ROLE load_reader WITH (select)` - the order an administrator must keep, so that no
   reader ever reads the catalog without its filter.
4. **Wait for the readers**: as a reader (`load-eu`'s credentials, a session per call so the front seats each call
   anew), one statement whose value is `true` only when the catalog reads as `sales` does - `count(*)` of
   `dyn<i>.orders` equal to `sales.orders`' (the same table, the same filter), and no `customers.phone` unmasked - at
   most `visible_s` (default 30). Each try is counted: answered, not yet (an error: the node has not got the change),
   wrong (another value: read without the filter or the mask - a failure). The time to the first answer, and to
   `visible_tries` answers in a row (default 5, so that more than one node is likely to have answered), is the
   **propagation time**.
5. **Take back an older one**: for the cycle `i - keep` (default `keep` 2): `REVOKE CATALOG dyn<i-keep> FROM ROLE
   load_reader`; the reader's read must be refused (any error) `visible_tries` times in a row within `visible_s`; then
   `DROP VIRTUAL CATALOG dyn<i-keep> CASCADE`.

The sources stay attached while the load runs: detaching a source in use drains its nodes (hugr-node spec 010), which
is a test of its own. When the load ends the generator drops the catalogs still published; the next run's load step
drops any `dyn*` catalog left and detaches every `dynsrc*` source first, while the groups are at rest (an unused
source's detach is a hot change), so a run starts clean.

A cycle fails when a statement fails, the reader reads a wrong value, or a step does not reach its state within
`visible_s`; a failed cycle fails the load. The report adds a table: cycles, the publishing time, the propagation time
(first answer, and in a row), the revoke time (p50, p95, max), and the tries by outcome.

### The readers while the catalog changes

The other clients run unchanged. Their numbers show the flushes. The report adds, from the collector, what each `users`
and `etl` node's counters grew by over the load: the policy reloads (`acl.policy.reloads`), the cache loads
(`acl.policy.cache_loads`), the mean decision time (`acl.rewrite.duration`, its sum over its count) and the source
cache resets by database and level (`acl.source.cache_resets`). The metadata browsers list the catalogs, so they list
`dyn*` as it comes and goes: a listing must never fail ("the policy changed while the listing was built" is gone since
duckdb-acl spec 213).

### dbt's sources: two reset modes

`LOAD_CACHE_RESET` picks how `etl_pg` (the PostgreSQL store dbt creates and drops tables in) is reset on the other etl
node:

- `default` (the default): no script of the load's. PostgreSQL's default applies (duckdb-acl spec 216: one attachment
  cleared, at every level).
- `configured`: the administrator sets it with spec 218's statements, at the three levels, with an explicit text
  (`ACL ADMIN ALTER SOURCE etl_pg SET CACHE RESET TABLE | SCHEMA | SOURCE '…'`).

The load's old binding (`CALL postgres_clear_cache()`, which cleared the policy store's attachment too) is removed. The
report says which mode ran, and how many resets ran per database and level (`acl.source.cache_resets`).

dbt's DuckLake (`taxi`) has no cache to reset across nodes: its default is nothing, in both modes.

## Security

- `load-admin` is an administrator like the demo's, its secret in a Secret, never printed.
- The new sources use the sources' existing secret (`load_pg`), resolved by the nodes from tresor. No credential is
  written into the profile.
- A reader reads `dyn<i>` only through its grant: the row filter and the mask are checked on the sampled answers, as
  for `sales`.

## Testing

- `test/load/gen`'s unit tests: the cycle's number in its statements, the wait for a row of answers (a try that
  fails starts the row again, a deadline ends it) and the tries counted by outcome.
- A local run on minikube in each reset mode, compared with a run without the catalog administrator.
- Passes as spec 020 does, plus: every cycle ends, no reader gets an error but the refusals it must get, no listing
  fails.

## Alternatives considered

- **Attach a new database each cycle** (a new PostgreSQL database per cycle). More realistic, but it needs a secret per
  database. An alias over the same database is a new attachment to every node, which is what is tested.
- **Detach a source in the cycle.** Rejected here: it drains the group's nodes, which spec 010's tests cover. A later
  run may add it.
- **A separate program for the administrator.** Rejected: the generator already has the Flight client, the sessions,
  the token and the report.
