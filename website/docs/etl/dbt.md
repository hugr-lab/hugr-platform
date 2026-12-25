# Running dbt on the platform

dbt runs on your machine or as a job, with dbt-duckdb. It attaches the platform through the front's quack door and
sends every statement to a node, so the models read and write in the platform, under the ETL role's grants, in the
platform's names.

This page follows the working example that the platform's load test runs,
[`test/load/dbt`](https://github.com/hugr-lab/hugr-platform/tree/main/test/load/dbt). Each snippet names the file it
is trimmed from.

## How it works

- dbt-duckdb opens a local DuckDB file. None of the ETL's data is kept there.
- A small dbt-duckdb plugin, `quack_connect.py`, attaches the platform through the front as `remote`, with the ETL
  principal's token.
- Every cursor dbt opens runs `CONNECT remote` first. From then on, each statement on the cursor goes whole to the node:
  the models' SQL, dbt's DDL and its introspection. acl reads them there as the ETL principal's statements.
- The reads and the writes run on the node. No row passes through dbt's process.
- The models name the platform's objects: they read `taxi.trips` and `sales.orders`, and they create
  `taxi.marts.<model>`.

Without `CONNECT`, an attached catalog reads remote tables into the client, unless every table of a statement is
remote (a `CREATE TABLE … AS` over remote tables only is sent whole). That is why the plugin connects every cursor.

## What you need

On the client:

- Python with `duckdb` at the nodes' DuckDB version, and `dbt-duckdb`.
- DuckDB's `httpfs` and `quack` extensions, installed once.
- The front's quack address (port 9494) and the CA its certificate is checked against: see [the front](../connect/front.md).
- An access token of the ETL principal, for the nodes.

From `test/load/dbt/Dockerfile`:

```sh
pip install duckdb==2.0.1 dbt-duckdb==1.11.1
python3 -c "import duckdb; duckdb.sql('INSTALL httpfs; INSTALL quack')"
```

On the platform, set up once by an administrator:

- [the ETL role](#the-etl-role) and its grants;
- [the ETL group](#the-etl-group), whose nodes open the quack door;
- the schemas the models are written into: see [where the data lives](./layouts.md).

## The profile

From `test/load/dbt/profiles.yml`:

```yaml
load:
  target: platform
  outputs:
    platform:
      type: duckdb
      path: "{{ env_var('LOAD_DB') }}"
      threads: 1
      module_paths: ["."]
      plugins:
        - module: quack_connect
```

- `path` is the local DuckDB file dbt-duckdb opens.
- `module_paths` lets dbt-duckdb load the plugin from the project's folder.
- `threads: 1`: see [why one thread](#why-one-thread).

## The plugin

From `test/load/dbt/quack_connect.py`:

```python
import os

from dbt.adapters.duckdb.plugins import BasePlugin


class Plugin(BasePlugin):
    def configure_connection(self, conn):
        conn.execute("LOAD httpfs")
        conn.execute("LOAD quack")
        conn.execute(f"SET GLOBAL ca_cert_file = '{os.environ['LOAD_CA']}'")
        conn.execute(f"ATTACH 'quack:{os.environ['LOAD_DOOR']}' AS remote "
                     f"(TYPE quack, TOKEN '{os.environ['ACL_TOKEN']}')")

    def configure_cursor(self, cursor):
        cursor.execute("CONNECT remote")
        cursor.execute("SELECT attach_lazy_sources('taxi')")
```

- `configure_connection` runs on the DuckDB connection dbt-duckdb opens:
  - it loads `httpfs` and `quack`;
  - it sets `ca_cert_file` before the `ATTACH`, because the profile's own settings reach only the cursors;
  - it attaches the front's quack door as `remote`, with the token.
- `configure_cursor` runs on every cursor dbt opens:
  - `CONNECT remote` puts the cursor in a CONNECT block: each of its statements goes to the node as written;
  - `attach_lazy_sources('taxi')` is needed only when the group's source set is lazy: see
    [its source set](#its-source-set).

The plugin reads its values from the environment:

| variable | what |
| --- | --- |
| `LOAD_DOOR` | the front's quack address, `<host>:9494` |
| `LOAD_CA` | the CA file the front's certificate is checked against |
| `ACL_TOKEN` | the ETL principal's access token |
| `LOAD_DB` | the local DuckDB file (`profiles.yml`) |

Pass the token in the environment, never in a file. The example's `run.py` gets a fresh one for each `dbt run` with the
client-credentials flow of the ETL service account's client at the IdP. The other ways a DuckDB client gets a token
are on [the duckdb CLI page](../connect/duckdb-cli.md).

### Why one thread

Every cursor `CONNECT`s the one quack connection the plugin attached. A statement sent on it while another runs
supersedes the running one on the node. So the profile keeps `threads: 1`, and dbt runs one statement at a time.

### Transactions

`CONNECT` adds no transaction, but dbt does: it sends `BEGIN` before a model and `COMMIT` after it, and both reach the
node. So on the node a `table` model is one transaction: the `CREATE TABLE … AS` of `<model>__dbt_tmp`, the renames and
the `COMMIT`. A model that fails is rolled back, and the table of the last run stays.

This matters for a model that reads SQL Server: a transaction has one connection to a source. A join that SQL Server can
run itself is sent there whole and loses nothing. When the node has to join two tables of that source itself (a function
SQL Server does not have, for example), it first copies what it reads of each to the node, instead of streaming it. For
large tables:

- give each a staging model of its own, which selects only the columns and rows the ETL needs, and join the staging
  tables;
- do not set `disable_transactions: true` in the profile to avoid it: each statement then commits by itself, and a
  model that fails between the renames leaves its table missing.

A PostgreSQL source is read in parallel in a transaction too, unless the model also writes to that PostgreSQL (staging
tables in the same database): then what it reads from there is first copied whole to the node, on one connection.

More on the ways to send a statement:
[duckdb-acl's quack page](https://hugr-lab.github.io/duckdb-acl/clients/quack/#three-ways-to-send-a-statement).

## The models, in the platform's names

dbt names a relation `<database>.<schema>.<identifier>`. On the node, acl reads a DDL's name as
`[<catalog>.]<schema>.<object>` (duckdb-acl spec 113): the first part is a catalog when it names a virtual catalog
the principal holds a grant on. So a model's `database` is a virtual catalog, its `schema` is a schema of it where the
role may create tables, and the table is made there.

From `test/load/dbt/models/daily.sql`:

```sql
{{ config(materialized='table', database='taxi', schema='marts', alias='daily_' ~ var('runner')) }}
select t.day, t.vendor, z.Borough as borough, count(*) as trips, sum(t.fare_amount) as fares
from {{ ref('stg_trips') }} t
join taxi.zones z on t.zone = z.LocationID
group by all
```

The `runner` variable gives each of the load test's parallel runners its own tables. A project with one runner needs
no alias.

dbt's default schema name is `<target schema>_<schema>`. The example's macro keeps the schema as the model writes it.
From `test/load/dbt/macros/generate_schema_name.sql`:

```sql
{% macro generate_schema_name(custom_schema_name, node) -%}
    {%- if custom_schema_name is none -%}{{ target.schema }}{%- else -%}{{ custom_schema_name | trim }}{%- endif -%}
{%- endmacro %}
```

What dbt runs on the node, and how acl answers it
([duckdb-acl's schema grants](https://hugr-lab.github.io/duckdb-acl/management-sql/#schema-grants)):

- `CREATE SCHEMA IF NOT EXISTS` of a schema the role holds is a no-op. A principal never creates a schema: the
  administrator makes them.
- The `table` materialization creates the model's `__dbt_tmp` table with `CREATE TABLE … AS`, then swaps it in with
  `ALTER TABLE … RENAME`. That needs `create` and `drop` on the schema.
- `DROP TABLE … CASCADE` of the backup table: acl takes the `CASCADE` off, so a drop never reaches past the one table.
- dbt's introspection (`system.information_schema.*`, `duckdb_indexes()`, `duckdb_constraints()`) reads the
  principal's own listings. The last two answer empty: a principal's catalogs hold no index or constraint.

The example's models are all `table`s. duckdb-acl spec 113 also ran the `view` and `incremental` (`append`)
materializations through quack. duckdb-acl's docs say the `delete+insert` and `merge` incremental strategies fail in a
quack client that is only attached. In a CONNECT block they have not been tested.

## Running it

```sh
export LOAD_DOOR=<front host>:9494
export LOAD_CA=<path to the CA file>
export LOAD_DB=etl.duckdb
export ACL_TOKEN=<the ETL principal's access token>
dbt run --profiles-dir .
```

The load test runs it the same way, with its variables: `dbt run --profiles-dir . --vars '<json>'`.

When the ETL group has no node, the front holds the `ATTACH` while the operator starts one, then seats it there. On the
load test's laptop cluster that took about 30 seconds. After the last session ends and the group's idle time passes,
the group goes back to zero: see [scaling](../operations/scaling.md).

## The ETL role

The role the ETL principal's token maps to (see [identity](../install/identity.md)) reads the sources and creates and
drops tables in its own schemas. From `test/load/lib/policy.sh`:

```sql
CREATE ROLE IF NOT EXISTS load_etl;
-- what it reads; taxi is its MAIN catalog
GRANT CATALOG sales TO ROLE load_etl WITH (select);
GRANT CATALOG taxi TO ROLE load_etl WITH (select) MAIN;
-- where dbt creates and drops its tables: live aliases in the MAIN catalog
CREATE VIRTUAL SCHEMA IF NOT EXISTS taxi.marts AS taxi.marts COMMENT 'the ETL marts (DuckLake)';
CREATE VIRTUAL SCHEMA IF NOT EXISTS taxi.staging AS etl_pg.staging COMMENT 'the ETL intermediate tables (PostgreSQL)';
GRANT SCHEMA taxi.marts TO ROLE load_etl WITH (select, insert, update, delete, merge, ingest, create, drop);
GRANT SCHEMA taxi.staging TO ROLE load_etl WITH (select, insert, update, delete, merge, ingest, create, drop);
-- only with a lazy source set (below)
GRANT FUNCTION attach_lazy_sources TO ROLE load_etl;
```

- An administrator with the `policy` bundle runs these through the front, as written here. The load test runs them from
  a Job, each behind `ACL ADMIN`.
- A live alias (`AS <physical schema>`) resolves every name under it in place: a table dbt creates is visible at once.
  [Where the data lives](./layouts.md) sets up both schemas.
- `create` and `drop` on a schema grant are the right to create and drop objects in that schema. Neither implies the
  other, and the schemas themselves stay the administrator's.
- In the role's MAIN catalog, a quack client that only attaches the platform sees the schemas as `remote.marts` and
  `remote.staging`. The dbt models name them in three parts, `taxi.marts.<model>`.
- `ingest` is the capability of a door's bulk load (duckdb-acl spec 173), for a client that loads through the door.
- Tracing the ETL's statements needs `trace` on the MAIN grant: see [debugging](./debugging.md).

## The ETL group

The ETL runs on a group of its own, `etl`. A group has three faces, joined by its name (see [concepts](../concepts.md)):
a resource group in the policy, a `HugrNodeGroup` for its nodes, and the profile's items for the group.

### The resource group

From `test/load/lib/policy.sh`:

```sql
CREATE OR REPLACE RESOURCE GROUP etl (max_result_rows 2000000, queue_priority 5) COMMENT 'the load test: ETL';
GRANT RESOURCE GROUP etl TO ROLE load_etl;
```

A node of the group serves the sessions of principals that hold it, with the group's limits. The front seats the ETL
principal's `ATTACH` on one of its nodes.

### The nodes

The load test makes the `HugrNodeGroup` `etl` from another group's spec, with its own identity and scaling. The fields
it sets, from `test/load/lib/groups.sh`:

```yaml
spec:
  identity:
    clientID: <the etl group's client at the IdP>
  scaling:
    mode: auto
    min: 0
    max: 2
    idle: 3m
  doors:
    quack: true
```

- `min: 0`: the group stops when nobody uses it, and the ETL's first `ATTACH` starts it.
- `doors.quack: true`: dbt comes through quack. Through the front, a group without the door answers a quack client
  503.
- The fields are in [the resources' reference](../reference/resources.md).

### Its source set

By default a group's nodes attach every source. A source set lists the only sources they attach
([a group's source set](../node/cluster.md#a-groups-source-set)): for the ETL, what it reads and writes.

dbt needs every table it reads or made in an earlier run attached before it starts:

- a quack client binds the catalog when it attaches;
- dbt lists its relations before it runs any model, and before its `on-run-start` hooks;
- a listing never wakes a lazy source ([a lazy source](../node/cluster.md#a-lazy-source)), so a table dbt made in an
  earlier run would be missing from the listing, and the run would fail on "already exists".

There are three ways to have them attached.

**A lazy set, woken by the plugin: the example's way.** The load test keeps `etl`'s set lazy
(`CLUSTER SET SOURCES … LAZY`): its nodes start without the sources. It then needs two things:

- the plugin's `SELECT attach_lazy_sources('taxi')` on every cursor, right after `CONNECT`. It attaches every lazy
  source behind the catalog's objects that the principal may read, and answers how many. `on-run-start` is too late
  for it;
- `GRANT FUNCTION attach_lazy_sources TO ROLE load_etl`: the function is in the `node` category, nobody's until granted
  ([duckdb-acl](https://hugr-lab.github.io/duckdb-acl/management-sql/#a-lazy-source-attached-by-a-client)).

**A set without `LAZY`.** Every listed source is attached when a node starts, and the plugin needs no
`attach_lazy_sources`:

```sql
CLUSTER SET SOURCES (taxi, northwind, etl_pg) IN GROUP etl;
```

The nodes then hold every listed source attached for as long as they run.

**A set that follows the grants.** The nodes attach the sources the group's roles are granted when they start, and the
plugin needs no `attach_lazy_sources`. A new grant adds its source, so there is no list to keep:

```sql
CLUSTER SET SOURCES GRANTED IN GROUP etl;
```

It needs hugr-node v0.6.13 or later. A source the role reads by no grant of the policy (a physical function, for example)
is not in the set: use a list for it.

Writing the set needs the `cluster` bundle. To check that a list has every source the ETL role reaches:

```sql
SELECT * FROM platform.group_sources(['etl']);
```

A row with `listed = false` is a source the group's roles reach but its nodes do not attach. Every read of it there is
refused, and the row's `repair` is the statement that lists it.

A node of a group with a source list writes no policy. Run the policy and profile writes through a node of a group that
attaches every source. A principal's own DDL, dbt's, runs on the `etl` nodes.
