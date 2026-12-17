# The duckdb CLI (quack)

A duckdb process attaches the platform through the front's quack door. The attached catalog is your virtual catalog:
what the policy lets you read and write, enforced on the node. This page covers the platform's part; the quack client
itself is on duckdb-acl's [duckdb + quack page](https://hugr-lab.github.io/duckdb-acl/clients/quack/).

## Before you start

- **The address**: `quack:<front-host>:9494` (see [The front](./front.md#the-address)). The host must not be a
  loopback one: a quack client attached to `localhost` or `127.0.0.1` speaks plain HTTP (duckdb-acl's
  [quack page](https://hugr-lab.github.io/duckdb-acl/clients/quack/)), and the front, which serves TLS only, refuses it.
  A `kubectl port-forward` to the front does not work for quack for that reason; DBeaver and the JDBC driver (Flight)
  are not affected.
- **A quack door on your group**: the front seats a quack client only on a node whose group opens the quack door
  (`doors.quack: true`). Without one you get the front's "no node" refusal.
- **The DuckDB release the nodes run** (`duckdbVersion` in the chart's values, v2.0.1 by default). The load test's
  quack clients use that release.
- **httpfs and quack**, from DuckDB's repository: `INSTALL httpfs; INSTALL quack;` once.
- **Trust in the front's certificate**: if it comes from the platform's internal CA, point duckdb at that CA with
  `SET ca_cert_file = '<ca.pem>'`.

Three ways to give the door a token follow: a token you already have, a sign-in from the CLI, or the platform's door
secret in tresor.

## With a token

As the load test's quack clients attach (`test/load/quack/worker.py`):

```sql
LOAD httpfs; LOAD quack;
SET ca_cert_file = '<ca.pem>';
ATTACH 'quack:<front-host>:9494' AS hugr (TYPE quack, TOKEN '<access token>');
FROM hugr.<schema>.<table> LIMIT 10;
```

The token must be one the policy accepts (its issuer, audience and `azp`). The door checks it at `ATTACH`: when it
expires, attach again with a fresh one. The load test attaches again every 4 minutes for its 5-minute tokens.

## Signing in from the CLI

quack's `oidc` provider runs the sign-in at `CREATE SECRET` and keeps the token where `ATTACH` looks for it:

```sql
CREATE SECRET hugr_signin (TYPE quack, PROVIDER oidc, SCOPE 'quack:<front-host>:9494',
                           CLIENT_ID '<client-id>', FLOW 'device');
ATTACH 'quack:<front-host>:9494' AS hugr (TYPE quack);
```

- `ISSUER` may be left out: the front answers the door's discovery document (`/.well-known/quack-auth`) from a node,
  which names the issuer. Name `ISSUER` when the door names several.
- `<client-id>` is a public client at the IdP whose tokens a policy client accepts, such as the desktop client of
  [The client you sign in with](./dbeaver.md#the-client-you-sign-in-with).
- The device flow runs between your machine and the IdP, so the IdP must be reachable from your machine.
- When the token expires, `CREATE OR REPLACE SECRET` mints a new one.

The other flows (`password`, `client_credentials`, `token`), the refresh and the refusals are on duckdb-acl's
[duckdb + quack page](https://hugr-lab.github.io/duckdb-acl/clients/quack/#oidc-without-hand-carried-tokens).

## Through tresor: the doors' secret

At install, `hugr-init` writes the doors' secret `hugr_door` into tresor: a quack secret whose token tresor mints for
whoever reads it, for the nodes' audience. With tresor attached, DuckDB finds `hugr_door` by its scope, and you paste
no token:

```sql
INSTALL tresor FROM community;
ATTACH 'tresor:<tresor-host>' AS corp;                      -- sign in to tresor once
FROM which_secret('quack:<front-host>:9494', 'quack');      -- the secret ATTACH will use: tresor's
ATTACH 'quack:<front-host>:9494' AS hugr (TYPE quack);
```

`<tresor-host>` is the tresor-server your organisation runs for the platform; tresor's own sign-in is in its
[README](https://github.com/hugr-lab/tresor). `hugr_door` serves you when:

- `hugrInit.door.scopes` names `quack:<front-host>:9494`, the host in lower case;
- `hugrInit.door.grants` names one of your roles or groups in tresor;
- the policy has a client for the token tresor mints (its `azp` is tresor's exchange client:
  `firstPolicy.clients`). See [Installing the charts](../install/charts.md) and [Identity](../install/identity.md).

The console's SQL page enters the platform the same way.

## Sessions

- **One `ATTACH` is one session on one node**, and one of that node's quack seats. Every message carries the
  connection id that names the node, so the front sends it there. `DETACH` (or leaving duckdb) ends it.
- **A session's state stays with it**: `USE`, settings, a transaction. A `CREATE TEMP TABLE` of yours stays in your
  own duckdb and never reaches the node.
- **When the node goes away**, the next statement is answered `acl: this connection is not known on this node -
  connect again`. `DETACH` and attach again; the front seats you on another node.
- **A bulk insert** (`INSERT INTO hugr.<schema>.<table> SELECT …`) needs the `ingest` capability on the target besides
  `insert`. See duckdb-acl's [duckdb + quack page](https://hugr-lab.github.io/duckdb-acl/clients/quack/).

dbt connects the same way through its own `quack_connect.py`: see [ETL with dbt](../etl/dbt.md).
