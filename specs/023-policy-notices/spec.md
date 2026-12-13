# Spec 023: the orchestrator relays policy-write notices to the platform's nodes

- **Status**: accepted (2026-12-13)
- **Date**: 2026-12-12

## Summary

This is the orchestrator's half of duckdb-acl spec 213's stage 3. hugr-node spec 057 is the node's half.

When a node writes the policy, acl reports the version it made. The node tells the orchestrator, and the orchestrator
tells every node of the platform. Each node passes the notice to acl, which reads what changed from the store's log
and drops only that. With notices delivered, acl stops polling the store every second (`acl_policy_notices`).

The owner, 2026-12-12: "with versions and what changed, right"; "a poll is not needed". Delivery is the platform's
job: node → orchestrator → the platform's nodes.

## Problem

- **acl alone is one node.** It learns of another node's write only by its freshness check, a poll of the store every
  `acl_version_check_interval` (a second). Every node reads the store every second, whether anything changed or not.
- **Spec 020's load test** showed the cost of that design before spec 213: dbt over quack made about 950 policy
  writes in 5 minutes, and every one flushed every node's caches.
- **Spec 213 gives the contract and no transport:**
  - out: `NodeTraits::policy_written(version)`, after a write commits;
  - in: `PolicyStore::PolicyNotice(version)`, for each notice relayed.

  Carrying the notice between nodes is the platform's.

## Design

### The node API

Two routes, each authenticated by the pod's bound token as `/v1/heartbeat` is (spec 001):

```text
POST /v1/policy-written            {"version": N}            204
GET  /v1/policy-notices?after=S                              200 {"seq": S', "version": V} | 204 (no notice yet)
```

- **`POST /v1/policy-written`**: a node reports a version its write made. It answers at once and never waits on the
  relay.
- **`GET /v1/policy-notices`**: a long poll. It answers as soon as the platform's notice sequence is past `after`,
  with the newest notice. After 25 seconds with none, it answers 204 and the node asks again.
  - `after` is the orchestrator's sequence, not a policy version. A version a node reports is relayed whatever it is
    (see Security), so the order is the orchestrator's own count.
  - With no `after`, the newest notice is answered at once. A node that starts, or a replica that restarts, then
    begins from the current state.
- **Platform**: a notice belongs to the pod's platform, and is relayed only to that platform's nodes.

### Any replica, one sequence

Every replica answers the node API (spec 001: scale by statelessness). The notice state is therefore in Kubernetes:
one ConfigMap per platform, `hugr-policy-notices-<platform>`, holding `seq` and `version`.

- **Writing.** A replica keeps the newest version reported to it and writes the ConfigMap at most every 250
  milliseconds, by compare-and-set: `seq + 1`, and the version. A burst of writes on one node therefore costs a few
  API updates, not one per write.
- **Waking.** Every replica watches the ConfigMap through the manager's cache and wakes its long polls when `seq`
  moves. A node's notice reaches the other nodes within the watch's latency plus the 250 ms window.
- **Lost state is harmless.** If the ConfigMap is deleted, the next report makes it again from `seq` 1. A node that
  waits after a larger `seq` is answered at once, since a sequence that went backwards is answered as new.

### What the platform does not do

- **It never says what changed.** A notice carries a version only. acl reads what changed from the store's log, where
  only a policy writer can write (spec 213 D).
- **It never writes the policy,** and it never prunes `policy_changes`: acl's writer keeps the log's tail.

### Audit and metrics (spec 022)

- **No record per notice.** acl's own `written` event is the record of the write, with who and what.
- **Counters:**
  - `hugr.policy.notices`, by direction (`reported`, `relayed`);
  - `hugr.policy.listeners`, the long polls open on the replica.

### The charts and the demo

- **hugr-platform chart.** `platform.spec.node.catalogSchema: 31`, `catalogMinReader: 30` arrive with the
  hugr-node release that carries duckdb-acl spec 213, whose catalog is schema 31.
- **The demo:**
  - its first profile sets `pg_staleness_query_enabled = true` (duckdb-acl's policy-catalog.md). Without it, a
    source table another node made is missing from a node's listings;
  - a check: a grant written on a node of group a is served on a node of group b that had the old one cached;
  - `hugr.policy.notices` counts both directions;
  - acl's `written` event is on the collector (as built: its counter).

## Security

- **Who may report and listen.** Only a pod of one of the platform's groups, by its bound token, as for the
  heartbeat. A node is relayed only its own platform's notices.
- **A notice is never trusted for content.** It carries a version, never what changed. A lost, late, repeated or
  forged notice costs a node one extra read of the store at most (spec 213 D). A compromised node can make every node
  read the store more often, never cache a stale grant.
- **Bounded API load.** One compare-and-set per replica per 250 ms, whatever the nodes report.
- **No secret.** Nothing in a notice, the ConfigMap or the counters is one.

## Testing

- **Unit, the node API:**
  - a report answers 204 at once, and a long poll after the previous `seq` is answered with the new version;
  - a long poll times out with 204;
  - no `after` answers the current notice at once;
  - a pod of another platform is not relayed this platform's notices;
  - an unauthenticated report or poll is refused.
- **Unit, the sequence:**
  - a burst of reports within the window is one write;
  - two replicas (two servers over one fake client) wake each other's polls;
  - a deleted ConfigMap starts again.
- **envtest:** a report on one replica wakes a poll on another, through a real API server.
- **The demo:** the checks above, on hugr-node from spec 057.

## As built

- **The watch.** The manager caches no ConfigMaps, so each replica runs its own informer over the ConfigMaps labelled
  `platform.hugr.io/policy-notices` (`notices.Watch`, on every replica, not only the leader). Reads for the
  compare-and-set go to the API server directly.
- **The first write is at once.** A replica writes a report straight away and then at most once per window while
  reports keep coming. The window throttles a burst; it does not delay a single write.
- **The version never goes back.** Reports that meet, on one replica within its window or on two replicas, keep the
  largest version. Otherwise a node that wrote the smaller version could be told only its own and miss the larger.
  - A version forged larger makes every node read the store at each check, as the poll did. It never makes a node
    miss a write.
  - After the policy catalog is replaced by one whose versions start lower, delete the ConfigMap; until then the
    nodes read the store at each check.
- **A watch that fell behind.** Before a long poll answers 204, the replica reads the ConfigMap once more from the API
  server. A replica whose informer is not current still answers within a poll's time, 25 seconds.
- **A poll the API server cannot answer.** When a replica has not seen the ConfigMap yet and cannot read it, the poll
  answers `{0, -1}` at once. `-1` is "something may have changed", which is never wrong.
- **The demo's check:**
  - it writes a row filter for analyst_b on a node of a after analyst_b read through the old grant on a node of b, so
    the grant is in b's cache. Both nodes run with `acl_policy_notices` on, so only a notice makes b read the change.
    A listing would not prove it: acl's listings read the store when they find it moved (spec 213);
  - the check allows 30 seconds and reports the time it measured. Each read is a new client's session through a port
    forward, so the demo cannot measure two seconds;
  - acl's `written` event is checked as its counter `acl.policy.writes`: whether the log record is kept depends on the
    node's audit level, while the counter always is.
- **A pod of another platform.** One namespace holds one platform, so the isolation is tested in the relay: a notice
  of one platform does not wake another's poll.

## Alternatives considered

- **The notice in the heartbeat's answer.** It needs no new route, but the heartbeat interval is 15 seconds by default,
  so a node would apply another's write later than acl's own one-second poll does today.
- **The orchestrator calling each node.** The nodes serve only their doors, behind a token for people. A route for the
  orchestrator on every node would be a new door to secure.
- **The leader alone relaying.** Any replica answers the nodes (spec 001), and a node's long poll may reach any of
  them. The ConfigMap is the shared state Kubernetes already gives.
- **The policy version as the sequence.** A version a node reports could be forged larger than the store's, and a
  maximum kept by the orchestrator would then never move again. The orchestrator's own count cannot be pushed that
  way.
- **acl's audit stream as the transport** (spec 213 D's alternatives): it is optional, batched and lossy, and a node
  would trust a stream others can write.
