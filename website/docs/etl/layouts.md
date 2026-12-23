# Where the ETL's data lives

The ETL's sources, its intermediate tables and its marts can all be the platform's. dbt reads and writes them on the
node, under the ETL role's grants, and nothing is copied to dbt's machine. This page shows the layouts the load test
runs and how each part is set up.

## The example's catalog

The example's ETL role, `load_etl`, works in its MAIN catalog `taxi` and reads one more catalog, `sales`:

| virtual name | what | physical |
| --- | --- | --- |
| `taxi.trips`, `taxi.zones` | sources | the DuckLake attached as `taxi` |
| `sales.orders` | a source in another catalog | PostgreSQL, attached as `northwind` |
| `taxi.landing_payments` | files dropped into S3, read as the user | `s3://landing/payments/` |
| `taxi.staging` | intermediate tables | PostgreSQL, attached as `etl_pg`, schema `staging` |
| `taxi.marts` | marts | the DuckLake `taxi`, schema `marts` |

`taxi.staging` and `taxi.marts` are live schema aliases where the role creates and drops tables (see
[the ETL role](./dbt.md#the-etl-role)).

## Two layouts

- **Staging in PostgreSQL, marts in DuckLake.** The intermediate tables sit in an OLTP store, here the ETL's own
  PostgreSQL database `etl`. The marts are in the DuckLake.
- **Everything in DuckLake.** The intermediate tables sit beside the marts.

The example picks the layout with a variable. The intermediate model is written into `var('stage')`, from
`test/load/dbt/models/stg_trips.sql`:

```sql
{{ config(materialized='table', database='taxi', schema=var('stage'), alias='stg_trips_' ~ var('runner')) }}
select cast(tpep_pickup_datetime as date) as day, VendorID as vendor, PULocationID as zone, fare_amount
from taxi.trips
where cast(tpep_pickup_datetime as date) = date '2024-01-01' + {{ var('day_offset') }}
```

`stage: staging` puts it in PostgreSQL, `stage: marts` in the DuckLake. The marts' models always name `schema='marts'`.
The load test runs both layouts side by side.

### A schema dbt writes into

Each schema dbt writes into is set up once, in this order.

1. **The physical schema exists.** A principal never creates a schema. The load test makes `staging` in the ETL's
   PostgreSQL database, owned by the login the nodes use for it, and runs `CREATE SCHEMA IF NOT EXISTS taxi.marts` in
   a DuckDB that attaches the DuckLake.
2. **The nodes attach the source.** Its credential is a secret in tresor, granted `use` to the nodes' principal, and
   the source is an item of the cluster profile (the `cluster` bundle). From `test/load/lib/policy.sh`, tresor's
   side, written by tresor's administrator:

   ```sql
   CREATE OR REPLACE PERSISTENT SECRET load_pg_etl IN owner (TYPE postgres, HOST '<host>', PORT '5432',
       DATABASE 'etl', USER '<login>', PASSWORD '<password>');
   CALL owner.grant_secret('load_pg_etl', '<the nodes principal>', ['use']);
   ```

   and the profile's side:

   ```sql
   CLUSTER ATTACH '' AS etl_pg (TYPE postgres, SECRET load_pg_etl);
   ```

   The source is also in [the ETL group's source set](./dbt.md#its-source-set).
3. **A live alias in the role's MAIN catalog**, the `policy` bundle's:

   ```sql
   CREATE VIRTUAL SCHEMA IF NOT EXISTS taxi.marts AS taxi.marts COMMENT 'the ETL marts (DuckLake)';
   CREATE VIRTUAL SCHEMA IF NOT EXISTS taxi.staging AS etl_pg.staging COMMENT 'the ETL intermediate tables (PostgreSQL)';
   ```

4. **A schema grant with `create` and `drop`** to the ETL role (see [the ETL role](./dbt.md#the-etl-role)).
5. **The marts' readers.** The people who read the marts get `select` on the schema. From the load test:

   ```sql
   GRANT SCHEMA taxi.marts TO ROLE load_reader WITH (select);
   ```

## Files in S3, read as the user

A node reads with its own secrets. A file that only the ETL user may read is read in the user's context (duckdb-acl
spec 207). acl runs the read on a connection of its own, bound to the user's session, and there tresor gives the
user's own secrets instead of the node's. In the load test the nodes hold no secret for `s3://landing/`: their S3
secrets are scoped to the sources' buckets.

What it takes:

1. **The user's secret in tresor**, granted to the ETL role only, never to the nodes. From
   `test/load/lib/policy.sh`, written by tresor's administrator:

   ```sql
   CREATE OR REPLACE PERSISTENT SECRET load_etl_landing IN owner (TYPE s3, KEY_ID '<key id>', SECRET '<secret key>',
       ENDPOINT '<s3 endpoint>', URL_STYLE 'path', REGION '<region>', SCOPE 's3://landing/');
   CALL owner.grant_secret('load_etl_landing', 'role:load_etl', ['use']);
   ```

2. **The nodes act for their sessions at tresor.** When a session opens, its node exchanges the session's token at the
   IdP for a token meant for tresor, and tresor grants it the delegation. On Keycloak the `etl` group's client needs the
   standard token exchange switch, and the ETL principal's tokens name that client in their audience: see
   [identity](../install/identity.md). Without it the user's secret is never read. It needs tresor-server 0.10.1 or
   later.
3. **A way in**, one of these or both (the `policy` bundle's):
   - **A grant `AS USER`.** The role's own call of the reader runs in its context. Its first argument must be a remote
     path. From the load test:

     ```sql
     GRANT FUNCTION read_parquet TABLE TO ROLE load_etl AS USER;
     GRANT FUNCTION read_csv TABLE TO ROLE load_etl AS USER;
     ```

   - **A view on `acl_user_call`**, an object of the platform that a model reads by name. From
     `test/load/lib/policy.sh`:

     ```sql
     CREATE OR REPLACE VIRTUAL VIEW taxi.landing_payments
         (payment_id BIGINT, physician_id BIGINT, paid_on DATE, amount DOUBLE, nature VARCHAR)
         AS SELECT * FROM acl_user_call('SELECT payment_id, physician_id, CAST(paid_on AS DATE) AS paid_on, amount, nature
            FROM read_parquet(''s3://landing/payments/*/*.parquet'', hive_partitioning = true)');
     ```

     The text inside the call runs as the reader's own statement, so the reader needs the rights to what it calls:
     here `read_parquet`. The view declares its columns: its shape is the reader's, so it cannot be probed where it is
     written.

On Azure the secret holds no key: the ETL's application reads with its own token, see
[An application's own access to Azure storage](../install/identity.md#an-applications-own-access-to-azure-storage).

A call in the user's context needs a session. A quack `ATTACH` has one. A gateway's per-statement prefix
(`ACL ROLE`, `ACL TOKEN`) has none, and the call is refused there.

The model reads the view like any table. From `test/load/dbt/models/landing_daily.sql`:

```sql
{{ config(materialized='table', database='taxi', schema=var('stage'), alias='landing_daily_' ~ var('runner')) }}
select paid_on, nature, count(*) as payments, sum(amount) as amount
from taxi.landing_payments
group by all
```

A role's or a group's user context script sets what such a call's connection starts with, such as its memory budget
([duckdb-acl's user context scripts](https://hugr-lab.github.io/duckdb-acl/management-sql/#user-context-scripts)).

## When dbt changes a table: the other nodes' caches

dbt creates, renames and drops tables through the node its session is on. Each source extension keeps its own cache of
the schemas, tables and columns of what a node attached. The DDL updates that node's cache only. Until another node
resets its own, a table dbt made may be "not found" there or missing from its listings, and a dropped one still
listed.

acl resets them (duckdb-acl spec 214):

- A principal's `CREATE TABLE`, `DROP TABLE` or `ALTER TABLE … RENAME` in a source, which is what dbt's models are,
  writes a `source` row to the policy's change log. Inside a transaction it is written at the `COMMIT`.
- The orchestrator's policy notices take the new version to every node. Each other node that has that catalog attached
  runs its reset script when it applies the version.
- Only an attached catalog is reset. A lazy source not woken yet, or one outside the node's group's source set, has no
  cache to reset.

Each extension has a default script, so the two layouts above need none of their own:

| source | default reset |
| --- | --- |
| PostgreSQL | the one attachment cleared, at every level: `SELECT count(*) FROM postgres_query(${database}, 'SELECT 1', clear_catalog_cache := true)` |
| DuckLake | nothing: each transaction reads the latest snapshot |
| SQL Server (`mssql`) | `mssql_invalidate_cache(…)`, at each level |
| MySQL | `mysql_clear_cache()` |

Do not turn on postgres_scanner's `pg_staleness_query_enabled`. With it, every lookup in a loaded schema first queries
PostgreSQL, and a policy catalog on PostgreSQL then slows every read
([duckdb-acl's policy catalog](https://hugr-lab.github.io/duckdb-acl/policy-catalog/#the-attached-sources-own-metadata-caches)).

### A source's own reset scripts

A script of the source's own replaces the default at one level: `TABLE`, `SCHEMA` or `SOURCE`. It runs as the node, so
writing it is the `policy` bundle's. `${database}`, `${schema}` and `${table}` in it become SQL string literals, and
`''` means nothing at that level. The load test runs in both modes; its configured mode writes, for each level:

```sql
ALTER SOURCE etl_pg SET CACHE RESET TABLE 'SELECT count(*) FROM postgres_query(${database}, ''SELECT 1'', clear_catalog_cache := true)';
```

and its default mode goes back to the extension's defaults:

```sql
ALTER SOURCE etl_pg DROP CACHE RESET;
```

`platform.source_cache_resets` lists what runs, per attached catalog and level. The console's Sources page shows the
same and edits it: see [the console](../console.md).

### A change made outside acl

A migration, or another tool writing into the source, makes a change acl does not see. Refresh the source, and every
node resets it, the one you run it on included:

- `REFRESH SOURCE etl_pg.staging` (or `etl_pg`, or `etl_pg.staging.<table>`): the `cluster` bundle's.
- The console's refresh action on a catalog, or its API as a pipeline's last step. The pipeline uses its own token
  from the IdP, and its principal holds the `cluster` bundle:

  ```sh
  curl -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
      -d '{"schema": "staging"}' "https://<console host>/api/v1/console/policy/sources/etl_pg/refresh"
  ```

  The body names a schema and a table, both optional.
- A principal given the function by name, by its virtual name:
  `GRANT FUNCTION refresh_source TO ROLE load_etl`, then `SELECT refresh_source('taxi.staging')`. It refreshes only
  what the principal may read.

Details: [duckdb-acl's sources](https://hugr-lab.github.io/duckdb-acl/management-sql/#sources).
