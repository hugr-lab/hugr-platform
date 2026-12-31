# SQL Server's clients

A linked server, Power BI, SSMS or a program over ODBC, JDBC or SqlClient reaches the platform as if it were a SQL
Server: through the front's TDS door, in T-SQL, under the same policy as every other client. The door is off by default.

:::note License
The T-SQL dialect and this door are duckdb-tsql's, under the Business Source License 1.1: free for your own internal
use; in a product or a service that you offer commercially it needs a commercial license.
:::

## Turning it on

1. Give the front the port. The operator opens the door on the front and on every node, which rolls the groups:

   ```yaml
   # the hugr-platform chart's values (in the umbrella chart hugr, under hugr-platform:)
   platform:
     spec:
       front:
         tdsPort: 1433
   ```

   The nodes' image must have the door (hugr-node's release notes say from which version).
2. Say which roles may use it. A role that says nothing has Flight SQL and quack only:

   ```sql
   ALTER ROLE reports SET DOORS (flight, quack, tds);
   ```

The certificate is the front's, as for the other doors, and it is renewed without a restart. Every connection is
encrypted; a client that cannot encrypt is refused.

## Connecting

- **Server**: `<front-host>,1433`. With the platform's internal CA the client's machine has to trust that CA
  (see [the front](./front.md#what-clients-need-from-you)).
- **A login and a password** of a native user of the policy, or an **access token** of its issuer (Entra). Every node
  knows a new user half a minute after it was created.
- **Database**: a catalog the principal holds; without one it is the main catalog.
- **Schema**: the one the catalog has. Objects without a schema of their own are in `main`; `dbo` is not another name of it.

```sql
EXEC sp_addlinkedserver @server = 'hugr', @srvproduct = '', @provider = 'MSOLEDBSQL', @datasrc = '<front-host>,1433',
    @provstr = 'Encrypt=yes'; -- SQL Server 2022 and 2025
EXEC sp_addlinkedsrvlogin 'hugr', 'false', NULL, 'reports', '<password>';
SELECT * FROM OPENQUERY(hugr, 'SELECT region, sum(amount) AS amount FROM orders GROUP BY region');
```

What the dialect takes, and what a linked server can do, is in duckdb-acl's
[SQL Server clients](https://hugr-lab.github.io/duckdb-acl/clients/sql-server/).

## A group that is asleep

When the client's resource group has no node, the front asks the operator for one and holds the client for up to
`front.tdsHoldSeconds` (8 by default). Then the client hears error **40613**, "not currently available", as from an Azure
SQL database that is paused. A node takes longer than that to start, so the client has to sign in again:

| Client | What to set |
| --- | --- |
| JDBC | `loginTimeout=120;connectRetryCount=5;connectRetryInterval=15` |
| SqlClient (.NET) | `Connect Timeout=120;ConnectRetryCount=5;ConnectRetryInterval=15`, or a retry of the program's own |
| duckdb's mssql extension | tries again by itself |
| `sqlcmd`, go-mssqldb, FreeTDS, a linked server | do not try again: repeat the statement, or keep a node |

Keep `min: 1` for a group behind a linked server or a report people wait for (see [Scaling](../operations/scaling.md)).

## When a sign-in is refused

| Error | Meaning |
| --- | --- |
| 18456 | the login, the password or the token is not accepted, or no role of the user may use this door; the reason is in the audit |
| 40501, state 2 | the nodes of the user's group are full |
| 40501, state 1 | not now: the node checks too many passwords, or cannot read its policy |
| 40613 | no node of the user's group is there yet, or the node did not answer |

## What to know

- **One connection of the client is one connection to a node.** When that node goes away the connection ends, with its
  transaction and temporary tables. A pool connects again by itself.
- **When the front is updated**, its open TDS connections go on for `front.tdsDrainSeconds` (30 by default) and are cut
  then: Flight and quack clients move to another replica between two calls, a SQL Server client cannot. Raise it where
  loads run long over one connection.
- A load balancer before the front has to pass TCP as it is (an L4 balancer); TLS ends at the front.
