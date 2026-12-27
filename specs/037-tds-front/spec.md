# Spec 037: SQL Server's clients through the front

- **Status**: implemented (accepted by the owner 2026-12-27); a node image with the door is a hugr-node release to come
- **Date**: 2026-12-27
- **Follows**: spec 002 (the front), spec 011 (waking a group at 0), duckdb-acl spec 250 (the TDS door)

## Summary

The front gets a third door: TDS, the protocol of SQL Server. A linked server, Power BI or an ODBC program connects to
one address, and the front seats it on a node of its resource group, as it seats a quack client.

## Problem

duckdb-acl's nodes learn to speak TDS. The nodes are closed to clients, and the front passes only Flight SQL and quack.
TDS is neither HTTP nor plain TLS: before TDS 8 the TLS handshake runs inside the protocol's own first messages, so no
ordinary proxy can end it.

## Design

As for quack, by the owner's word (2026-12-27): a client is seated again only when its resource group is another one or
the node has no room, and a group without a node is woken.

### One connection

1. **TLS.** The front ends the client's TLS with its public certificate, which it reads again when it is renewed. TDS 8
   begins with TLS; TDS 7.x begins with PRELOGIN and carries the handshake in its packets. A connection without
   encryption is refused.
2. **PRELOGIN** is answered before a node is known: MARS as the client asks, FEDAUTHREQUIRED as a node answers it (the
   policy is every node's; asked of any node, kept for a minute).
3. **LOGIN7** is read whole and the client is seated by it: `route.Seat` and `demand.Wait`, as a quack CONNECT.
4. **The node.** The front connects over TDS 8 (ALPN `tds/8.0`), verifies the node by the cluster CA and the group's name,
   and repeats the login. A client of TDS 7.x asks for packets of 16383 bytes at most, which the front writes into its
   LOGIN7: over TDS 8 a node would grant 32767.
5. **A driver without a token** (Entra): the node's FEDAUTHINFO goes to the client, the client's token to the node. At
   another node the front answers the FEDAUTHINFO by itself with the token it has.
6. **Signed in**: the node's answer goes to the client as it is, and from then on the front copies bytes. One connection
   of the client is one connection to a node. MARS, a cancel and the packet size need nothing of the front.

### Refusals

- **Another group**: the node's error with a number of its own, which carries the groups in the form of
  `x-acl-resource-groups`; a node says it only after it checked the login. Seated again, at most twice.
- **No room**: a 40501 that says so. Another node of the group, at most twice.
- **A node that does not answer** is passed over, as in spec 002, unless it had received the whole LOGIN7.
- Every other refusal, a wrong password among them, goes to the client as it was.
- **No node in the group**: the demand Lease is written and the operator starts one (spec 011). The front holds the client
  for `tdsHoldSeconds` (8), which is enough for a node about to be ready, and then answers **40613**, "not currently
  available", as Azure SQL does for a serverless database that sleeps. That is the error drivers know as passing: JDBC,
  SqlClient and duckdb's mssql try the login again. Holding longer would end in the driver's own timeout, which they do not
  try again. The node goes on starting between the tries: the Lease outlives the client by up to 30 s, and an idle
  node is stopped only after the group's `idle`.
- `sqlcmd`, go-mssqldb, FreeTDS and a linked server did not try a login again after 40501 (duckdb-tsql's test), so for them
  40613 is an error for a person or a job to repeat.
- How often a driver tries is its own setting, and the defaults are short for a node that takes a minute. The user docs
  give the settings that Microsoft gives for a sleeping database (JDBC: `loginTimeout=120;connectRetryCount=5;
  connectRetryInterval=15`), and say to keep `min: 1` for a group behind a linked server.

### When something ends

- A node that is gone closes the connection. Nothing moves: a client signs in again, and a pool does so by itself.
- A node that drains gets no new clients by its Lease; those it has go on until the operator ends them.
- **The front stops** (SIGTERM): no new connections, the open ones go on for `tdsDrainSeconds` (30, as spec 002) and
  are cut then. Unlike quack, whose every call is a request of its own, an open transaction is lost.
- TCP keepalive on both sides, so a balancer does not drop a quiet pool.

### Configuration

- **`HugrPlatform.spec.front.tdsPort`**: absent by default, and then no TDS door anywhere. Set (1433), the operator opens
  it on the front's Service and starts the door on the nodes: `HUGR_TDS`, `HUGR_TDS_CERT`, `HUGR_TDS_KEY` (hugr-node's own
  spec), the pair of the other doors. It adds the port to the groups' Services and to the NetworkPolicies. The change
  rolls the nodes.
- `spec.front.tdsHoldSeconds` (8) and `spec.front.tdsDrainSeconds` (30; the pod's grace period follows it): longer for loads that run
  long over one connection.
- `spec.front.address.tdsPort`: the port clients see, for the console, beside the other two.
- An endpoint without the port (a pod from before the change) is not seated for TDS.
- Which roles may use the door stays the policy's: `ALTER ROLE … SET DOORS (…, tds)` (duckdb-acl spec 251).

### Code

`internal/front/tdswire` (packets, PRELOGIN, LOGIN7, the tokens of a refusal and of FEDAUTHINFO; nothing else of the
protocol) and `internal/front/tdsproxy`. Written for this: the Go drivers are clients and keep their packets private.

### What it reports

A connection is two calls: its `login`, and the `session` after it, which ends `routed` when the client leaves and
`node_closed` when the node ends it. `hugr_front_calls`, `_reseats`, `_streams_open` and `_bytes` with `protocol="tds"`; a connection's log line has its node
and outcome, never a login's name, password or token.

## Security

- The front decides nothing: the node checks the login.
- **The front sees the client's password**, as it sees the token of every other call. It keeps the LOGIN7 and a token in
  memory until the login is over, wipes them then, or at once when the client leaves, and logs neither. A client held for
  a starting node is the longest case.
- **It reads before anyone judged the caller**, so it bounds what it reads: PRELOGIN 4 KiB, LOGIN7 and the token 128 KiB,
  30 s for each step that waits for the client but 5 min for a token (a person signs in); the connections by
  `--max-connections`.
- A login that names another server or asks for integrated sign-in goes to the node as it is and is refused there.

## Testing

- **Unit**: tdswire over messages recorded from ODBC 18, FreeTDS, go-mssqldb and MSOLEDBSQL; broken, cut and oversized
  ones; a fuzz target. The packet size lowered.
- **The proxy against a toy node**: TDS 7.x and 8; both re-seats and their limits; every other refusal unchanged; a token
  replayed at the second node; a client that leaves while it is held; a node that dies before and after LOGIN7; a renewed
  public certificate; SIGTERM; each packet for the client in a TLS record of its own (MSOLEDBSQL of SQL Server 2022 hangs up
  on two in one, found 2026-12-27; a node does the same from duckdb-tsql 4f2fb07 on).
- **Operator**: the golden files with and without `tdsPort`.
- **Two real nodes** (`test/front/tds.sh`): ODBC, FreeTDS and go-mssqldb, a node of another group, 3 million rows beside
  a direct connection.
- **The demo** (`check_tds`): tokens and a native user on each one's group over TDS 7.4 and 8; a role without the door; a
  group at 0 answers 40613 and serves the client that tries again.
- **By hand**: duckdb-acl's whole TDS suite through the front, a full node and a linked server of a real SQL Server
  among it.

## Alternatives considered

- **Hold the client until the node is there**, as at quack: its login timeout would end the wait, and drivers do not try
  that error again.
- **A balancer on TCP alone**: it knows neither the group nor a node with no room.
- **TDS's own routing answer** (the client is sent to another address): the nodes would have to be reachable by clients.
- **The front proves itself to the nodes** (mTLS): needed only to hand on the client's address, which no door does today.
- **A pool of connections to the nodes**: later, if connections grow many.

## Follow-ups

- The client's address in the audit, for all three doors.
- duckdb-tsql first: version 8 of its contract, the refusals above in a form a program can read.
