# The JDBC driver

The duckdb-acl JDBC driver connects any JDBC tool or Java program to the platform through the front's Flight SQL door.
It is the driver inside the [DBeaver plugin](./dbeaver.md). This page covers the platform's part; every property is in
the [driver's README](https://github.com/hugr-lab/acl-clients/tree/main/jdbc).

## Get the driver

- **Maven Central**: `io.github.hugr-lab:acl-jdbc:<version>`.
- **One jar with its dependencies**: `acl-jdbc-<version>-all.jar`, with its `.sha256`, from the
  [acl-clients releases](https://github.com/hugr-lab/acl-clients/releases).

The driver's class is `io.github.hugrlab.acl.jdbc.AclDriver`. Arrow's memory layer needs one JVM flag:
`--add-opens=java.base/java.nio=ALL-UNNAMED`.

## Connect through the front

The URL is the front's Flight SQL address:

```text
jdbc:acl://<front-host>:32010
```

With no other property, the driver asks the door which issuer and client to use and signs you in: a browser window,
else a device code. The door must advertise a client with those flows; see
[The client you sign in with](./dbeaver.md#the-client-you-sign-in-with). Other sign-ins, chosen by `flow`:

- `password`: `user` and `password`; the node runs the IdP's password grant, or signs in a native user.
- `token`: `token`, an access token you already have, used as given and never refreshed.

Properties the platform makes you think about:

| Property | On the platform |
| --- | --- |
| `tlsRootCerts` | a PEM file with the CA of the front's certificate, when it is the platform's internal CA |
| `catalog`, `schema` | where the connection starts (`USE`) |
| `acl.mode` | `data` (default), `manage` (every statement is management), or `native` (`passthrough` only) |

There is no property for the group: the front seats the connection on a node of your resource group (see
[The front](./front.md#which-node-a-connection-lands-on)).

## A program with a token

The load test's JDBC worker connects this way, with a token its service client got from the IdP (trimmed from
`test/load/jdbc/Worker.java`):

```java
Properties props = new Properties();
props.setProperty("flow", "token");
props.setProperty("token", token);              // an access token for the nodes' audience
props.setProperty("tlsRootCerts", caFile);      // the CA of the front's certificate
props.setProperty("discovery", "false");        // do not ask the door for its issuers and clients
Connection conn = DriverManager.getConnection("jdbc:acl://<front-host>:32010", props);
```

It runs with the flag above (`test/load/jdbc/Dockerfile`):

```sh
java --add-opens=java.base/java.nio=ALL-UNNAMED -cp acl-jdbc.jar:classes Worker
```

The token must be one the policy accepts: its issuer is the policy's, and a policy client takes its audience and its
`azp`. A service's own client (client credentials) needs a policy client of its own; see duckdb-acl's
[issuers and clients](https://hugr-lab.github.io/duckdb-acl/authentication/#issuers-and-clients).

## Sessions

- **One connection is one session on one node.** The driver keeps the front's cookie, so every statement of the
  connection runs on the node that seated it: transactions (auto-commit off), temp tables and `USE` work.
- **The token is checked when the connection opens.** With `flow=token` the driver never refreshes it: open a new
  connection with a fresh token before it expires. The load test opens one every 4 minutes for its 5-minute tokens.
  The interactive sign-ins refresh their tokens by themselves for the next connection.
- **Closing the connection closes its session** on the node (acl-jdbc 0.1.2 and later), instead of leaving it to the
  node's idle timeout.

## Bulk loads

The driver's connection offers Flight SQL's ingest (`AclIngest`), including a load by key. Each load needs the
`ingest` capability on the target besides its verb. See the
[driver's README](https://github.com/hugr-lab/acl-clients/tree/main/jdbc).
