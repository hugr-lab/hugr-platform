# Scaling node groups

A node group runs a number of nodes of one size. It is sized by hand, or by its load between a minimum and a maximum.
However a node goes, it drains first: it takes no new session, and the sessions it holds get time to end.

## Sizing a group by hand

A group's count is its `spec.replicas`.

- **In the console**, a group's dialog "How the group is sized", Manual, sets the count. It needs the `cluster`
  bundle.
- **With `kubectl`**, patch the resource (the group has no `scale` subresource, so `kubectl scale` does not apply):

  ```sh
  kubectl -n hugr patch hng etl --type merge -p '{"spec":{"replicas":3}}'
  ```

A change of the count adds or removes pods and touches no other pod. A change of any other field (the size, the
doors, `drainSeconds`, `restartedAt`) rolls the group pod by pod, each pod drained, a new one up before an old one
goes.

A count of 0 stops the group's nodes. The policy's default group seats every new connection first, so keep it
running.

### The plan

The `HugrPlatform`'s plan bounds every group: `spec.plan.sizes` (the sizes allowed) and `spec.plan.maxNodes` (the
nodes over every group of the namespace).

- **When a group is written**, the operator's webhook checks the change against the plan, summed over every group,
  and refuses it with its reason. An auto group counts at its maximum. A change that does not grow a group (a
  scale-down, a restart) passes even while the namespace is past the plan.
- **When it is reconciled**, the operator checks again, since two changes may each fit alone and not together. A
  group past the plan keeps what already runs and says `Refused` in its conditions, with the reason. Nothing that runs
  is taken away by itself.

## Autoscaling

With `spec.scaling.mode: auto`, the operator writes the group's `replicas` from its load, between `min` and `max`.

```yaml
spec:
  scaling:
    mode: auto          # manual (the default) or auto
    min: 0              # 0 lets the group stop when nobody uses it
    max: 4
    idle: 30m           # a node with no session this long stops, while the group is above min
    cooldown: 2m        # no second step for the group within it
    scaleUp:            # a node is added when every placeable node passes one of these for `for`
      memoryUsed: 80    #   working memory, percent of memory_limit (the main signal)
      tempUsed: 80      #   spill, percent of max_temp_directory_size
      sessionsUsed: 90  #   live sessions, percent of the node's acl_max_sessions
      seatsUsed: 90     #   quack seats seated, percent
      memoryAsked: 90   #   room for statements held and asked, percent
      cpuWaited: 50     #   time a thread waited for a CPU, percent of the last minute
      streamsWaiting: 1 #   streams waiting for the stream budget
      for: 60s
    scaleDown:          # a node is drained when the load fits in one node fewer
      load: 60          #   percent
      for: 5m
      idle: 5m          #   the drained node goes once it has had no session this long
```

The values shown are the defaults. The webhook refuses `min` above `max`, a `max` below 1, a `cooldown` under 30
seconds, an `idle` outside 1 minute to 24 hours, and a `scaleDown.load` at or above the lowest `scaleUp` share
(`cpuWaited` aside).

### Growing

The leader looks at each auto group every 5 seconds. When every placeable node of the group has passed one
`scaleUp` threshold for `for`, the group grows by one node, up to `max`, and then waits `cooldown`. A node that is
still starting counts as capacity on its way: no second step while one is starting.

Memory counts in two parts: the working memory against `memory_limit`, and the spill against `max_temp_directory_size`.

The CPU's use is no signal: DuckDB takes every thread it is given, so one big query fills a node. `cpuWaited` is the
wait instead: the share of the last minute in which a thread of the node was ready to run and had no CPU. One heavy
query waits for almost nothing; several aggregations or joins at once wait for each other. On a node of 4 cores 8 such
clients waited about 55% of the time, and each query took 8 times as long as alone. A node that runs more threads than
it has cores (`threads` in the group's script) waits with a single heavy query already, about 40% with twice as many:
raise the threshold there. The signal needs a node with duckdb-acl spec 258 and a kernel with cgroup v2 and pressure
accounting; without them it is left out.

`memoryAsked` looks ahead of both. A node gives its reads a share of `memory_limit` (`acl_read_max_percent`, 25 by
default) and lets the next one wait when they fill it; computations wait only when the `operator_memory_limit` of their
sessions together pass `memory_limit`. The signal is how much of that room the running statements hold and the waiting
ones ask, averaged over about 30 seconds, so a queue that comes and goes between two heartbeats still counts. Above
100% statements wait. A read counts for what it asks during its first seconds (`acl_read_warmup`, 5 by default), then for
what it holds; a result its client stopped reading does not count. On a small node one starting read can ask for the
whole share: raise `acl_read_max_percent` in the group's session script if the group mostly serves reads.

A node past 95% of either (the node setting `acl_node_admit_memory`) takes no new session or stream. The front seats
a new client on another node of the group, and the queries already running keep what is left.

### Shrinking

A busy node is never stopped to shrink a group. Scaling ends no session.

- **By load.** The group's load is the worst of its working memory, spill, sessions, quack seats, the memory its
  statements ask and the wait for a CPU (as a part of `cpuWaited`: half of the threshold is a load of 50%), taken as if one
  node fewer carried it. When it has stayed below `scaleDown.load` for `scaleDown.for`,
  one node is drained: the one with the fewest sessions. It takes no new connection. Its Flight sessions
  [move to the other nodes](#sessions-that-move) as their clients go on working, and the rest keep working there until
  they end by themselves. Once it has had no session for `scaleDown.idle`, it goes. If the load comes back first,
  it is resumed.
- **By idleness.** A node with no session for `idle` stops, while the group is above `min`.

### Down to zero

A group with `min: 0` stops its last node once it has had no session for `idle`. When a client of that group then
connects, the front holds it and asks the operator for a node, through a Lease `hugr-demand-…` in the platform's
namespace. The operator starts `max(1, min)` nodes at once, and the front seats the client as soon as one takes
sessions.

- The front holds a client for up to 5 minutes, or until the client's own timeout ends the wait. A client that
  reconnects is held again while the node comes up. On a cluster that adds a VM for the node (often 3 to 6 minutes
  with a cluster autoscaler), a wake takes that long.
- A client whose group cannot start (a manual group, one past the plan, one at its maximum) hears "no node" within 15
  seconds.
- **The policy's default group keeps at least one node,** whatever its `min`. It seats every new connection first;
  without one of its nodes, nothing names the group a client belongs to, and nothing wakes.

### In the console

The group's dialog switches between Manual and By its load, and edits `min`, `max` and `idle`. It warns when a change
takes effect at once: a `max` below the nodes running stops them now, and a `min` above them starts nodes now.

The thresholds (`scaleUp`, `scaleDown`) and `cooldown` are set where the group is defined, with `kubectl` or GitOps.
The console writes only the mode, the bounds and `idle`, and it refuses a count for an auto group. Its writes take over
the fields they name: a group a GitOps tool applies then needs `--force-conflicts` there, or its scaling left to the
console.

### What the autoscaler did

`status.scaling` of the group keeps the autoscaler's state: `last` (`at`, `from`, `to`, `reason`), `pressureSince`,
and the node drained for a scale-down (`surplus`). The console shows the last step with its reason, the drained node,
and "Starts on the first client" for a group at 0. The orchestrator's audit records each step (`autoscale`, `drain`,
`demand`): see [Observability](./observability.md#the-events).

## How a node goes: the drain

Every way a node goes - a scale-down, a roll, a restart, a group deleted - ends its pod, and the node drains:

1. It stops seating new sessions. The front no longer places new connections on it.
2. Its Flight sessions [move to the group's other nodes](#sessions-that-move) as their clients go on working.
3. It waits until the sessions left end, or until the group's `spec.drainSeconds` (300 by default) has passed.
4. It ends the sessions left, stops its doors and exits.

The pod's grace period is `drainSeconds` plus 30 seconds. The node's side is in
[Running a platform node](../node/node.md#stopping).

- **Which pod goes on a scale-down.** The operator ranks the pods for deletion: a lost node first, then an idle node
  of an auto group, then the node with the fewest sessions.
- **Connections that do not move** keep reaching their draining node until their sessions end: quack's, TDS's, and a
  Flight session that something holds there.
- **A roll** has at most one pod more than the group's count: a new pod is ready before an old one drains. The
  group's PodDisruptionBudget lets an eviction (a cluster node drained, for example) take one of its pods at a time.
- **Changing `drainSeconds`** rolls the group, in the console as with `kubectl`.

### Sessions that move

When a node drains, the front sends the next statement of each of its Flight sessions to another node of the group. The
session goes with it, with its current schema and its settings, and the client sees nothing of it. The front then closes
the session on the node it left.

A session stays on its node while:

- it has an open transaction or a temporary table, or it views the catalog as a role;
- it has an open prepared statement. JDBC and ADBC prepare every statement, so close each one when it is done. An ADBC
  cursor that runs the same text again runs the statement it prepared before, and a JDBC `Statement` that runs twice
  leaves the first one open until the connection ends;
- it reads a result;
- its token has expired: the node serves the session on, and no other node would take it;
- the group has no other node that takes sessions.

What to know:

- **An expired token.** Once the node is gone, the client gets `acl: authentication failed` and has to connect again
  with a new token. Let a connection pool replace its connections before their tokens expire.
- **A temporary table that a session script made** does not hold the session. The new node's script makes it again,
  without the rows the client wrote into it.

What moves with a session is in duckdb-acl's
[deployment](https://hugr-lab.github.io/duckdb-acl/deployment/#a-session-moves-to-another-node) page.

### Draining one node by hand

The console's node page drains or resumes one node (`DRAIN NODE`, `RESUME NODE` on that node). It needs the `operate`
bundle. The node takes no new session until it is resumed, and its Flight sessions move away as on any drain. Its pod
stays: this is not a scale-down.

### A node that drains by itself

A node whose resource group the policy no longer has drains itself, and resumes when the group is back. The group's
status says `Draining`, and its pods stay until someone scales the group down or deletes it.
