# Debugging a dbt run

Two tools show what a dbt run did on the platform. Tracing records each statement of your session, with its text, its
outcome and its timings, for you to read back. Lineage sends what each model wrote, and from what, to an OpenLineage
backend.

## Tracing your own statements

The audit records acl's decisions about a statement, never its text (duckdb-acl spec 069), and it is the operator's. A
traced session records each of its statements for its own principal to read back (duckdb-acl spec 222):

- the text as dbt sent it;
- what came of it, and the error dbt was told;
- the virtual objects it named;
- how long acl's decision and the execution took;
- how many rows came back.

Tracing needs nodes with duckdb-acl spec 222: hugr-node v0.6.4 or later.

### 1. Grant `trace`, and `explain` for the plans

`trace` is a capability of the role's MAIN catalog grant. It is never part of a grant's default capabilities and never
inherited, so it is granted by name. With `explain` as well, a record also says how the statement ran: the operator
tree with each operator's time and rows, the rows scanned, the bytes read and the peak memory, in virtual names.

For the example's role, whose MAIN catalog is `taxi`:

```sql
GRANT CATALOG taxi TO ROLE load_etl WITH (select, trace, explain) MAIN;
```

A role that already has the grant changes its capabilities:

```sql
ALTER GRANT CATALOG taxi TO ROLE load_etl SET CAPS '{"select": true, "trace": true, "explain": true}';
```

### 2. Switch it on in `on-run-start`

In `dbt_project.yml`:

```yaml
on-run-start:
  - "SET SESSION TRACE FOR 30 MINUTES"
```

- dbt runs the hook on a cursor the plugin has `CONNECT`ed, so the statement goes to the node as written, like the
  plugin's own statements (see [the plugin](./dbt.md#the-plugin)).
- A DuckDB client that has only attached the platform, with no `CONNECT`, sends it through quack instead:
  `FROM quack_query_by_name('remote', 'SET SESSION TRACE FOR 30 MINUTES')`, where `remote` is its alias for the
  platform. Written plainly there, it would not reach the node.
- One quack `ATTACH` is one node session, and the plugin attaches once per `dbt run`, so the hook covers the run's
  models. A new `ATTACH` starts untraced.
- Without `FOR`, a trace lasts 15 minutes. `acl_trace_max_minutes` caps it (60 by default), and the answer says when
  it did. The trace ends by itself. `SET SESSION TRACE` again restarts its clock, and `RESET SESSION TRACE` ends it.
- It answers `(ok, message)`: until when the session is traced.
- A role without `trace` is refused.

### 3. Read the records

```sql
SELECT seq, outcome, exec_us, rows_out, error, text FROM platform.traces ORDER BY seq;
```

- Over quack the `platform` catalog is otherwise hidden. A principal holding `trace` reads its own records there, on a
  `CONNECT`ed cursor as written, or from a DuckDB client that has only attached the platform:

  ```sql
  FROM quack_query_by_name('remote', 'SELECT seq, outcome, exec_us, text FROM platform.traces ORDER BY seq');
  ```

- You read the records of your identity (issuer and subject), from any of your sessions on that node. Reading them is
  not recorded.
- **The records stay on the node that ran the statements.** They are kept in that node's memory and nowhere else. A
  new connection through the front is seated on one node of the group. When the group runs more than one node, it may
  be another node, which holds none of them.

The slowest statements of the run:

```sql
SELECT seq, exec_us, rows_out, left(text, 120) AS text FROM platform.traces ORDER BY exec_us DESC LIMIT 10;
```

What a record holds:

| column | what |
| --- | --- |
| `text`, `text_truncated` | the statement as the client wrote it, cut at 256 KiB |
| `outcome`, `error` | `ok`; `error`: DuckDB's error as the client got it; `denied`: acl's refusal as raised |
| `objects` | the virtual objects it named, each with the capability it needed |
| `decide_us` | acl's decision |
| `exec_us` | the execution from its start to its end, a stream's fetches included |
| `rows_out` | the rows the client received |
| `params` | how many parameters the statement takes, never their values |
| `explained` | whether the columns below were recorded (the role holds `explain`) |
| `rows_scanned`, `bytes_read`, `peak_memory` | the statement's totals |
| `objects_profile` | per object read: its scans, rows, rows scanned, time and pushdown counts |
| `plan` | the operator tree as JSON. A scan of a table you did not name, such as a row policy's lookup, is `policy`, with no name |

A record never holds the rewritten SQL, a physical name, a policy's predicate or mask, a claim value or a parameter's
value. A statement that carries a credential (`CREATE SECRET`, `ATTACH`, a `SET` of a setting named like a secret,
password, token or key) is kept only up to its object's name, `CREATE SECRET sales_s3 (redacted)`, even for its own
writer. The full list is in [duckdb-acl's observability](https://hugr-lab.github.io/duckdb-acl/observability/#tracing-your-own-statements).

### How long records are kept

The records live in the node's memory, counted in its buffer pool. A restart drops them. They never go to the audit
or to acl-otel: the audit sees only that a session was traced (a `session` event `trace_on` / `trace_off`). Four node
settings bound them:

| setting | default | what |
| --- | --- | --- |
| `acl_trace_max_minutes` | 60 | the longest a trace runs |
| `acl_trace_keep_minutes` | 60 | how long a record stays after its trace ends |
| `acl_trace_max_records` | 10000 | a session's records; its oldest go first |
| `acl_trace_max_bytes` | 64 MiB | the node's records; the oldest go first |

They are settings of the cluster profile, which the `cluster` bundle writes, for one group too:

```sql
CLUSTER SET acl_trace_max_minutes = 120 IN GROUP etl;
```

### Tracing another session

An operator with the `operate` bundle traces someone else's session by its id, the `id` column of `platform.sessions`:

```sql
SET SESSION '<session id>' TRACE FOR 10 MINUTES;
RESET SESSION '<session id>' TRACE;
```

The right stays the role's: only a session whose principal holds `trace` can be traced, whoever switches it.
An administrator with `observe` reads every principal's records in `platform.traces`, with string and number literals
as `?` and an error by its class. See
[duckdb-acl's tracing a session](https://hugr-lab.github.io/duckdb-acl/management-sql/#tracing-a-session).

## Lineage

A node makes lineage facts for what is written through it (duckdb-acl spec 107), and acl-otel, built into the node,
sends them as OpenLineage events. Each write dbt makes is a run with column-level edges:

- a model's `CREATE TABLE … AS` of its `__dbt_tmp` table;
- the `ALTER TABLE … RENAME` that swaps it in: the old name in, the new name out.

So a backend can show the models' graph, from the sources through the intermediate tables to the marts.

The platform's demo has no OpenLineage receiver yet. Setting one up takes three steps.

1. **A receiver**: Marquez, DataHub, OpenMetadata, or Purview's OpenLineage endpoint.
2. **The nodes make the facts.** Two settings of the cluster profile, the `cluster` bundle's:

   ```sql
   CLUSTER SET acl_lineage_level = 'on';
   CLUSTER SET acl_lineage_namespace = 'acl://<name>';
   ```

   Without a namespace nothing is sent.
3. **acl-otel sends them.** The receiver is the whole cluster's one destination: a `passthrough` administrator sets it
   without `IN GROUP`:

   ```sql
   CLUSTER SET acl_otel_lineage = 'https://<receiver host>:<port>';
   ```

   - The path events are posted to is `acl_otel_lineage_endpoint` (default `api/v1/lineage`; DataHub's differs).
   - A key for the receiver is an `openlineage` secret in tresor, named by `acl_otel_lineage_secret`, never a value in
     the profile.
   - The settings are on [acl-otel's lineage page](https://hugr-lab.github.io/acl-otel/lineage/).

An administrator with `observe` checks it in `platform.lineage_status`, per node: the status, whether it sends, the
level and the namespace.

### Each model's runs under its name

A run belongs to the job named by the session's `acl_lineage_job`, or else to `sql:<hash of the statement>`. A
`pre-hook` names the job after the model:

```yaml
models:
  load_etl:
    +pre-hook: "SET acl_lineage_job = 'dbt.{{ model.name }}'"
```

As with the trace hook, the `CONNECT`ed cursor sends the `SET` to the node. `acl_lineage_job` is a setting a client
may set on its own session. The load test's example does not set it.

### A parent run

When dbt runs as a step of a pipeline that emits OpenLineage itself, the node's runs can name the pipeline's run as
their parent: `SET acl_lineage_parent = '<namespace>/<job>/<run id>'`, where the run id is a UUID. The channels and the
rules are in
[duckdb-acl's external jobs](https://hugr-lab.github.io/duckdb-acl/lineage/#external-jobs-dbt-spark-airflow).

What is emitted and how datasets are named: [duckdb-acl's lineage](https://hugr-lab.github.io/duckdb-acl/lineage/).
Where the platform's other telemetry goes: [observability](../operations/observability.md).
