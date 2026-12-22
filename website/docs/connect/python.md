# Python

A Python program reaches the platform through the front in one of two ways: ADBC on the front's Flight SQL door, or
duckdb's own package with quack on its quack door. This page covers the platform's part; the generic setup is on
[the ADBC driver's page](../clients/adbc.md) and duckdb-acl's
[duckdb + quack page](https://hugr-lab.github.io/duckdb-acl/clients/quack/).

## ADBC (Flight SQL)

`hugr-acl` signs in by itself, renews its token and keeps its session on one node:

```python
from hugr_acl import dbapi

with dbapi.connect("grpc+tls://<front-host>:32010", ca_file="front-ca.pem") as con, con.cursor() as cur:
    cur.execute("SELECT count(*) FROM <schema>.<table>")
    print(cur.fetchone())
```

Leave `ca_file` out when the machine trusts the front's certificate. A service that runs statements for its users takes
[a pool](../clients/pools.md) from the same package.

### The stock Flight SQL driver

Arrow's own driver works too, with a token you obtain yourself.

The front's own test connects so, with the cookie middleware on (trimmed from `test/front/flight_client.py`):

```python
import adbc_driver_flightsql.dbapi as dbapi
from adbc_driver_flightsql import DatabaseOptions

conn = dbapi.connect("grpc+tls://<front-host>:32010", db_kwargs={
    DatabaseOptions.AUTHORIZATION_HEADER.value: f"Bearer {token}",
    DatabaseOptions.WITH_COOKIE_MIDDLEWARE.value: "true",
})
with conn.cursor() as cur:
    cur.execute("SELECT count(*) FROM <schema>.<table>")
    print(cur.fetchone())
```

- **Keep the cookie middleware on.** It keeps the front's `acl_node` cookie, so the connection is one session on one
  node: transactions (manual commit), temp tables, `USE` and `adbc_ingest` work. Without it, each call is a session
  of its own. Statements and prepared statements still work, but nothing lasts from one call to the next; open such a
  connection with `autocommit=True`. See [What is sticky, and why](./front.md#what-is-sticky-and-why).
- **The token** must be one the policy accepts: its issuer, its audience and its `azp` match a policy client. A
  service's own client (client credentials) needs a policy client of its own; see duckdb-acl's
  [issuers and clients](https://hugr-lab.github.io/duckdb-acl/authentication/#issuers-and-clients).
- **A user name and password** instead of a token: `db_kwargs={"username": ..., "password": ...}`. The node runs the
  IdP's password grant for you (a policy client with `FLOWS (password)`), or signs in a native user.
- **The front's certificate**: if it comes from the platform's internal CA, give the driver that CA with ADBC's option
  `DatabaseOptions.TLS_ROOT_CERTS` (see ADBC's
  [Flight SQL driver options](https://github.com/apache/arrow-adbc/blob/main/docs/source/driver/flight_sql.rst)).
- **A DML statement** run with `cursor.execute()` runs when its result is read: call `fetchall()` before a commit or a
  rollback.

## duckdb with quack

The load test's quack clients connect so (trimmed from `test/load/quack/worker.py`):

```python
import duckdb

con = duckdb.connect()
con.execute("LOAD httpfs; LOAD quack")
con.execute("SET ca_cert_file = '<ca.pem>'")
con.execute(f"ATTACH 'quack:<front-host>:9494' AS remote (TYPE quack, TOKEN '{token}')")
rows = con.execute("SELECT count(*) FROM remote.<schema>.<table>").fetchall()
```

- **Use the nodes' DuckDB release**: the load test installs `duckdb==2.0.1`, the chart's default `duckdbVersion`, and
  runs `INSTALL httpfs; INSTALL quack` once.
- **The quack door** must be open on your group's nodes (`doors.quack: true`).
- **Each `duckdb.connect()` with an `ATTACH` is one session** on one node. The door checks the token at `ATTACH`:
  attach again with a fresh token before it expires. `con.close()` ends the session.
- **The other ways to give the token** (a sign-in by the `oidc` provider secret, or the doors' secret from tresor)
  work in Python as in the CLI: see [The duckdb CLI](./duckdb-cli.md).

For dbt, see [ETL with dbt](../etl/dbt.md).
