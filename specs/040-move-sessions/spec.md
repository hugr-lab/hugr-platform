# Spec 040: Flight sessions move to a node with room

- **Status**: accepted (2027-01-02); step 1 implemented
- **Date**: 2027-01-02
- **Follows**: spec 002 (the front), spec 011 (the autoscaler), duckdb-acl spec 135 (a session moves between nodes)

## Summary

When a node is overloaded and its group has a node with room, or when a node drains, the front sends the next statement
of a Flight session to another node, and the session goes with it. The client sees nothing. The orchestrator says when:
it marks the node in its Lease, and takes the mark off when the load is even. quack and TDS connections stay where they
are; only their new connections go elsewhere.

## Problem

- **A new node helps new clients only.** The autoscaler adds a node, and the sessions of the old one stay there: pools
  and consoles live for hours. The old node stays overloaded beside an empty one.
- **A drain waits for its sessions.** A node drained to shrink the group goes once its last session ends.

What a session holds is in the client's cookie already (duckdb-acl spec 135), and a node that does not know a session
makes it again from there. Today that happens only when the session's node is gone.

## Design

### The mode

The operator judges each group where it judges growth, on the same Leases.

- **On**: a node is past one of the group's `scaleUp` thresholds for `for`, and another node has room: placeable, not
  marked, and below every threshold by `margin`. The usual case is a node the autoscaler has just added. With no such
  node nothing is marked, and the group grows as today.
- **Off**: the node is below the thresholds by `margin`; or no other node has room any more; or `limit` has passed. The
  last one ends a mode that can move nothing more (quack, TDS, pinned sessions). That node is not marked again for
  `limit`.
- The mark is an annotation of the node's Lease, `platform.hugr.io/rebalance`, and is shown in the group's status. The
  node does not know of it and refuses nothing.
- No node is drained to shrink a group while one of the group is marked.

```yaml
spec:                  # HugrNodeGroup
  rebalance:
    enabled: true
    for: 60s
    margin: 20         # points of percent
    limit: 5m
```

### New clients

The front seats a new client on a marked node only when no other node of the group takes it. New is any call that
names no node: a Flight call without the cookie, quack's CONNECT, a TDS login. A Flight client that keeps no cookies
therefore leaves a marked node by itself.

### Moving a session

The front moves a session when its node is marked or drains, and all of these hold:

1. The call begins a statement: `GetFlightInfo` or `DoPut` with a statement's text, or `CreatePreparedStatement` (the
   JDBC and ADBC drivers prepare every statement). It names no ticket and no prepared statement: such a call goes to
   the node holding it, as today.
2. `acl_session_state` has no `pinned` (a transaction, a temporary table, view-as). A cookie the front cannot read
   counts as pinned. No cookie means that there is nothing to carry.
3. The session has no prepared statement open, and no other call running. The front counts both for each client
   connection and session, in memory, while the connection is open: all calls of one connection pass one replica.
4. The call's token has not expired, by its own `exp`. A node serves a live session on an expired token by default
   (duckdb-acl spec 059), a new one takes none. The front verifies nothing: a token it cannot read is the new node's to
   judge.
5. There is a node to take it: of the same group, placeable and not marked. For a marked node it must also have fewer
   sessions than the one left, with the moves since the last Lease counted in. Without this rule the fronts would
   empty a node before the operator sees the change, as the wait for the CPU is an average over a minute. For a
   drain this rule does not hold: everything that can go goes.

Then:

- **The call goes to the new node**, which makes the session from the cookie. Its answer, with the new cookies, goes to
  the client.
- **Any error of the new node is the client's answer**, as on any call: a token it refuses, a script that failed, a
  wrong statement. Nothing goes back to the old node. Only the re-seat of spec 002 stays as it is: a node that is
  full or drains passes the call to another one.
- **The old session is ended** as soon as a new node has answered, with an error or not: the client's cookie has all
  that the session was, so nothing is left hanging on the old node. The front sends `CloseSession` with the cookies and
  the token of the same call. If that is lost, the session ends by its idle timeout. A call that no node took leaves
  the session where it was.
- **So is a session its own node sent away.** A pool's session that begins to act for another user needs a seat, and a
  node that drains or is full refuses it (duckdb-acl spec 223); the front seats the call elsewhere (spec 002), and the
  session goes with it. That happens before the front sees the drain in the Lease. Found by three pools under a drain:
  the session stayed on the draining node until its idle timeout. It is not ended while it still has a prepared
  statement open or a result being read there.

### What does not move

- quack and TDS connections: they prove who they are only when they connect, and the front keeps no token.
- A pinned session, one that holds a prepared statement open, and one whose token has expired. In a drain the node waits
  for them, as today.

### Limits

- **A temporary table made by a session script** (duckdb-acl spec 181) does not pin: the new node's script makes it
  again, without the rows the client wrote into it. Accepted by the owner (2027-01-02); goes into the user docs.
- **A client with several connections sharing one cookie jar** may have a call the front replica does not see. The move
  then cuts its open stream, and the client runs the statement again.
- **An expired token**: the session stays until the node goes. The client's next call then gets `authentication failed`,
  and so does every later one until it connects again with a new token.
- **After a front restart** the counts begin anew. A call by an old prepared statement goes to its node and takes the
  session back there, without an error while that node lives.
- **Few heavy sessions**: with no more sessions than another node has, a marked node gives none away. Only new clients
  go elsewhere.
- A moved session has a new id in the audit and in the list of sessions; duckdb-acl writes an event `moved`.

### TDS: linked servers

A linked server does not try a refused login again, so a full node is an error for its query. The user docs get a
recipe: a resource group of its own for the roles of linked servers, with `min: 1` and autoscaling. No code.

## Security

- The new node verifies the token of the call and that the state is this principal's (duckdb-acl spec 135). The front
  decides nothing about a principal.
- The front reads `pinned` and nothing else of the state. A forged cookie can only lose its sender's own session state.
- The session's cookie is the key of the counts in memory, and is never logged. The front keeps no token past its call.
- The front's rights in Kubernetes stay as they are: it reads Leases. Only the operator writes the mark.

## Observability

- The outcome `moved` of `hugr_front_calls`, and the record `front.move` with both nodes.
- The group's status and the operator's audit: the mode on and off, for which node and why.

## Testing

- **The decision of the operator** (unit): on, off by each of the three ways, no node with room, a cooldown after
  `limit`, no shrink beside a marked node.
- **The front against fake nodes**: each condition by itself keeps the session; an error of the new node reaches the
  client and the call is sent nowhere else; `CloseSession` once a node took the call, and only then; the sessions'
  rule with a Lease that stands still; a marked node as the last choice.
- **Two real nodes** (`test/front`): JDBC, ADBC with cookies and pyarrow. `USE` and the time zone survive a move; a
  transaction, a temporary table and an open prepared statement stay; a pool acting for its users moves.
- **The load test**: a group grows under load; the old node's wait for the CPU goes down, no statement fails. The same
  with a drain: the time until the node is empty, before and after.

The drain under the load test (2027-01-02, minikube): 12 Flight clients and 4 JDBC connections that keep a session, 8
Flight clients with a session per call, on two nodes of the group `users`. Its `drainSeconds` is 120, and it is
restarted in the middle of a load of 110 s:

| The front | The two nodes were empty after | Sessions moved | Statements failed |
| --- | --- | --- | --- |
| v0.2.3 | 64 s and 62 s: when the load ended | 0 | 0 of 10417 |
| with step 1 | 2 s and 9 s | 16 | 0 of 10747 |
| with step 1, quack and TDS clients beside | 63 s and 61 s: when their connections closed | 16 | 0 of 14524 |

The sessions moved within 3 s of the drain, all but one, whose client's next statement came after 9 s. quack's and TDS's
connections hold a node as before.

## Steps

1. Moves on a drain: no thresholds needed, and it proves the move itself.
2. The mode.

## The clients (checked 2027-01-02)

A tap between each driver and a node, then two real nodes behind the front (`test/front/move_client.py`):

- **JDBC**: a statement and its prepared statement are closed with the JDBC `Statement`, so the session moves. But a
  `Statement` run twice leaves the first prepared statement open: Arrow's driver closes only the last one. Such a
  connection never moves. To fix in our driver, which wraps Arrow's (acl-clients).
- **ADBC**: closes the old statement before it prepares the next, and the last one with the cursor. A cursor that runs
  the same text again runs what it prepared, and holds the session.
- **An expired token**: the session worked on its node and failed on the new one, on every call after that. The JDBC
  driver keeps one token for the life of a connection, so a drain would have broken every connection older than its
  token. Hence condition 4 (the owner, 2027-01-02).

## Alternatives considered

- **Giving the call back to the old node when the new one refuses**: the nodes of a group are alike, so the old one
  would mostly say the same, and the front would need a sign that the statement did not run. Not worth it (the owner,
  2027-01-02).
- **The node decides which sessions go**: the front has all it needs to decide.
- **Each front judges the load by itself**: replicas would disagree. The operator sees the whole group already.
- **Draining an overloaded node**: it would refuse quack and TDS too, give away all sessions and count as no capacity.
- **Moving quack by a hint to the client**: only our own client would follow it.
