# The front: the clients' address

The front is the one address people and tools connect to. It proxies the nodes' doors - Flight SQL, quack and,
where it is on, TDS for SQL Server's clients - puts each new connection on a node that may take it, and sends every later call of that connection to the same node.
This page says where the front is, how it places a connection, and what a client sees when placement fails.

## The address

The operator runs the front when the `HugrPlatform` has `spec.front`. The `hugr-platform` chart sets
`platform.spec.front: {}` by default, so an install has a front unless the values remove it; removing it deletes the
front's objects. The front is a Deployment and a Service, both named `hugr-front`, in the platform's namespace.

| Door | Default port | Used by |
| --- | --- | --- |
| Flight SQL (gRPC over TLS) | 32010 | [DBeaver](./dbeaver.md), [the JDBC driver](./jdbc.md), [ADBC in Python](./python.md#adbc-flight-sql) |
| quack (HTTP over TLS) | 9494 | [the duckdb CLI](./duckdb-cli.md), [duckdb in Python](./python.md#duckdb-with-quack), [dbt](../etl/dbt.md) |
| TDS (SQL Server's protocol, encrypted) | off; `tdsPort`, usually 1433 | [SQL Server's clients](./sql-server.md) |

`spec.front` takes:

- `replicas`: 2 by default. Replicas share nothing, so any replica routes any call.
- `serviceType`: `ClusterIP` (the default) reaches the front from inside the cluster only. `LoadBalancer` is for
  clients outside the cluster (a cloud's L4 balancer, such as Azure's or an NLB).
- `flightPort` and `quackPort`: 32010 and 9494 by default.
- `tdsPort`: absent by default, and then neither the front nor the nodes have the TDS door. `tdsHoldSeconds` (8) and
  `tdsDrainSeconds` (30) are in [SQL Server's clients](./sql-server.md).
- `noNodeWaitSeconds`: how long a new connection waits for a node of its group, 5 by default (0 to 300). See
  [No node to take the connection](#no-node-to-take-the-connection).
- `certificate.secretName`: the Secret with the public certificate, `hugr-front` by default (the name is `hugr-front`
  or starts with `hugr-front-`).
- `caBundle`: what the front verifies the nodes by. It defaults to the platform's `caBundle`.
- `resources`: the front's container.

The chart issues the public certificate into the Secret `hugr-front`. It names `front.dnsNames`, `front.ipAddresses`
and always `hugr-front.<namespace>.svc`, which is the name the console dials for its SQL page. `front.issuerRef` names
the organisation's issuer; left empty, the platform's internal CA issues it. `front.secretName` brings a Secret of your
own instead; it must name `hugr-front.<namespace>.svc` too, or the console's SQL page fails.

```yaml
# the hugr-platform chart's values (in the umbrella chart hugr, the same keys under hugr-platform:)
front:
  dnsNames: [hugr.example.org]
  issuerRef: {name: <issuer>, kind: ClusterIssuer}
platform:
  spec:
    front:
      serviceType: LoadBalancer
```

The keys are documented in `charts/hugr-platform/values.yaml` and the CRD (see [Reference](../reference/values.md)).

### What clients need from you

- **`<front-host>`**: the load balancer's address, or the DNS name you point at it. Every client page uses it.
- **Trust in the certificate.** With the organisation's issuer, people's machines usually trust it already. With the
  internal CA, give clients that CA: the operator writes it into the ConfigMap `hugr-ca-bundle` with the public roots.
  Each client takes it its own way: `tlsRootCerts` in DBeaver and JDBC, `ca_cert_file` in duckdb, `TLS_ROOT_CERTS` in
  ADBC.
- **The doors' secret's scope.** `hugrInit.door.scopes` lists `quack:<front-host>:9494` (the host in lower case), so
  that tresor's `hugr_door` covers the front's quack door. See
  [the duckdb CLI](./duckdb-cli.md#through-tresor-the-doors-secret).

## Which node a connection lands on

Nothing on the client chooses a group or a node. The front seats a new connection, and the node decides whom it
serves:

1. The front seats the connection on a node of the policy's default group. If the nodes name no default group, any
   group's node will do. Of the group's placeable nodes it takes two at random and picks the one with more seats left,
   then the one with fewer sessions.
2. The node verifies the token. The front reads no token and decides nothing about a principal.
3. If the principal belongs to another resource group, the node refuses with `wrong_resource_group` and names the
   groups that serve the principal. The front seats the connection again, on a placeable node of the first of those
   groups that has one.
4. If the node is at capacity or draining, the front tries another node of the same group.

The front re-seats at most twice for each of these. After that, the node's refusal goes to the client as the node
wrote it.

A node is placeable when it is ready, its heartbeat (its Lease) is current, and the heartbeat says it admits new
sessions. A new pod is not placeable before its first heartbeat.

Which resource group a principal belongs to is the policy's: resource groups and the roles bound to them. See
[Node groups and the cluster profile](../node/cluster.md) and duckdb-acl's
[resource groups](https://hugr-lab.github.io/duckdb-acl/serving/#resource-groups).

A quack client is seated only on a node whose quack door is open: the group's `doors.quack: true`, or "Open the quack
door beside Flight" in [the console](../console.md#a-groups-page). A group with Flight only takes no quack client.

## What is sticky, and why

From the node's first answer on, every call of a connection goes to that node:

- **Flight SQL**: the node sets the cookie `acl_node` to its label, and the client sends it back on every call.
  DBeaver and the JDBC driver keep the cookie. ADBC keeps it only with its cookie middleware on (see
  [Python](./python.md#adbc-flight-sql)).
- **quack**: the connection id the node gives at CONNECT is `<label>.<random>`. The front reads the label from each
  message.

Why: a session lives on one node. Its transaction, temp tables, `USE`, settings and prepared statements are there, and
so are the node's caches. The front keeps no table of sessions: the label in the cookie or the connection id is the
route.

A Flight client that keeps no cookie still works, with limits. Each call is a session of its own: statements and
prepared statements work, because a statement's ticket and a prepared statement's handle name the node that made them.
There is no transaction, temp table or `USE` that lasts from one call to the next.

The label is the node's pod name, so it names the group. Do not name a group after anything secret.

## When a node drains or goes away

- **A draining node** takes no new connection. Its Flight sessions move to another node of the group with their next
  statement, and the client sees nothing of it; what holds a session on its node is in
  [Sessions that move](../operations/scaling.md#sessions-that-move). quack and TDS connections stay until they end.
- **A node that is gone**, on Flight: the next call is seated on another node of the group, and the session moves
  there. If something cannot move (an open transaction, for one), the call is refused once with a message that says
  what.
- **A node that is gone**, on quack: the call reaches a node that answers `acl: this connection is not known on this
  node - connect again`. The client attaches again and is seated anew.
- **A node that is gone**, on TDS: the client's connection ends, and the client signs in again.
- **A front replica that stops** tells its gRPC clients to move (HTTP/2 GOAWAY): they move to another replica between
  calls. Streams in flight get up to 30 seconds to end. A quack client opens a request per call and needs nothing.
  Open TDS connections go on for `tdsDrainSeconds` and are cut then.

## No node to take the connection

When the principal's group has no placeable node:

- The front waits up to `noNodeWaitSeconds` (5 by default) for one: a node coming up, a drain ending.
- Then it refuses: UNAVAILABLE on Flight, 503 on quack, with `hugr: no node of group <g> can take a new session -
  retry`.
- It never seats the connection on another group's node.

A group the autoscaler stopped at 0 nodes is woken by its first client. The front holds the client while the operator
starts a node and seats it once that node admits sessions. The hold ends at the front's limit (5 minutes by default) or
at the client's own timeout, whichever comes first; quack's HTTP client gives up after 30 seconds and connects again.
A TDS client is held for `tdsHoldSeconds` only and then [told to try again](./sql-server.md#a-group-that-is-asleep).
A group the operator cannot start is answered with the same "no node" refusal. See [Scaling](../operations/scaling.md).

## A service's pool: statements as its users

A service connected to the platform - an MCP server for agents, a GraphQL interface - keeps a few Flight connections
of its own principal and runs its users' statements over them, each call carrying the user's token as
`x-acl-act-as` (hugr-node v0.6.6 and later; duckdb-acl's
[A pool acts for its users](https://hugr-lab.github.io/duckdb-acl/serving/#a-pool-acts-for-its-users)). Through the
front it is an ordinary client:

- **The pool needs a session first.** Its first call (a driver's handshake, `GetSessionOptions`) runs nothing and gets
  the cookie; a call with the header and no cookie is refused. The front then sends every call of that connection,
  whichever user it acts for, to the same node.
- **The statement runs in the pool's resource group**, on the pool's node, with the pool session's limits. The user's
  rights decide it: grants, row filters, masks, functions, and a call in the user's context reads with the user's
  secrets in tresor.
- **The right is the policy's:** `ALTER ROLE <pool role> SET ACT FOR ROLES (<role>, …)` (the `policy` bundle). A user
  holding none of those roles, or a role that administers, is refused.
- **quack refuses the header**: a quack client sends one set of headers per connection.
- **The audit names the pool**: acl's records carry `acl.actor.*`, tresor's `tresor.actor` (see
  [Observability](../operations/observability.md)).

## What the front answers itself

Every other error a client sees comes from the node.

| Answer | What happened |
| --- | --- |
| `hugr: no node of group <g> can take a new session - retry` | no placeable node of the principal's group, after the wait |
| `hugr: the node did not answer` | every node the front tried was silent |
| `hugr: the node that holds this call's ticket or prepared statement is not in the fleet` | the node that made a ticket or a prepared statement is gone: run the statement again |
| HTTP 502 on a quack CONNECT | the node received the CONNECT and did not answer it; the front never sends a CONNECT to a second node |

Limits the front sets before anyone is verified:

- A gRPC message at most 256 MiB, and the first one within 30 seconds.
- A TDS client's PRELOGIN at most 4 KiB, its login and its token at most 128 KiB, each within 30 seconds (a token
  within 5 minutes: a person signs in).
- No compressed gRPC message: a client's `grpc-encoding` is refused.

## What the front does not do

- It authenticates nobody. A token passes through untouched; the node verifies it.
- It does not decide where a principal belongs. It follows the node's refusal.
- It does not expose a node's `/.well-known/acl-node` or `/metrics`. It does answer quack's
  `GET /.well-known/quack-auth` from a node, which the [OIDC provider secret](./duckdb-cli.md#signing-in-from-the-cli)
  uses to find the issuer.
- It logs no token, cookie value, connection id or body.

The front's own metrics and health are on an internal port, never on the public Service. See
[Observability](../operations/observability.md).
