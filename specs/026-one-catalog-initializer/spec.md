# Spec 026: one node initializes or migrates the policy catalog; the others wait for it

- **Status**: accepted (2026-12-13) - work starts after spec 025 and the load run
- **Date**: 2026-12-13

## Summary

A platform's first nodes start together. Each node whose bootstrap document carries the first policy finds the catalog
empty and creates its schema, so several nodes run acl's `CREATE TABLE IF NOT EXISTS` on the same PostgreSQL schema at
once. One of them fails and restarts. The 2026-12-13 load run showed it: both nodes of group a, `init failed at [CREATE
TABLE IF NOT EXISTS … role_claims …]`.

An upgrade is half covered:
- the canary alone migrates (spec 008);
- a pod of the new build that starts meanwhile is not held: a scale-up, the autoscaler, or a restart.

This spec makes the orchestrator name **one** node that prepares the catalog, whether it initializes an empty one or
migrates an older one. Every other node waits for it before it opens the catalog: at least one node is up first, then
the others.

The owner, 2026-12-13: initialization at deployment and migrations at upgrade both have to be thought through at
start, "сначала что бы стартанула одна нода (как минимум одна должна быть запущена) а потом уже другие".

## Problem

- **Initialization.** A node initializes when its document has the first policy and the catalog has no `meta` table
  (hugr-node step 5, `acl_use_db(…, true)`). With two or more replicas, or two groups starting at once, the inits race.
  - Run on PostgreSQL, acl's DDL collides; the loser exits and the kubelet restarts it.
  - The first policy is also written by every such node ("nodes that start together may both write it"). That is
    harmless today but wasted, and racing.
- **Migration.** The canary's document carries `catalog.migrate`, and the rollout waits for the canary (spec 008). A
  node of the new build that starts outside the rollout while the canary migrates, or before it, gets no migrate flag.
  It refuses the older catalog ("migrate it first") and crash-loops until the canary is done.
- **Crash-looping is the waiting mechanism today.** It works, but slowly (the kubelet's backoff grows to 5 minutes), and
  it reads as a failure in every status and log.

## Design

### One preparer, chosen by the orchestrator

- **The catalog's state** is what the nodes' heartbeats report (hugr-node spec 017's `catalog`: the stamp and the
  build's schema). The platform's status keeps it as `status.catalog`:
  - `schema`: the catalog's stamp; 0 or absent means not created;
  - `preparing`: the pod named to prepare it, and since when.
- **The preparer** is named by the node API when a pod asks for its bootstrap document while the catalog needs
  preparing:
  - **Initialize.** The catalog has no schema, which `status.catalog` knows from a heartbeat. With none reported yet,
    the first bootstrap of a fresh platform counts as initialize.
  - **Migrate.** The rollout is in its Canary phase with `migrate` (spec 008), and the pod is the canary.
  - **Choosing.** A Kubernetes Lease per platform, `hugr-catalog-<platform>`, is taken by compare-and-set for the
    first pod that asks. Every replica of the operator answers bootstrap, so the choice cannot be in memory. The holder
    gets `catalog.initialize: true` (or `migrate: true`) in its document, and it alone writes the first policy.
- **The others** asking meanwhile are answered `503` with `Retry-After` and one sentence: "the catalog is being prepared
  by <pod>". They do not start.
- **The end.** The holder's heartbeat reports the catalog at the target schema. The status records it, the Lease is
  released, and the next bootstrap of every other pod is served.
- **A preparer that dies** stops renewing the Lease through its heartbeat. After the Lease's duration (60 s) the next
  pod that asks takes it. acl's init and migration are idempotent: init never touches a catalog that has its schema,
  and a migration runs in one transaction and answers "already" at the target. A second preparer therefore finishes
  what the first left.

### The node (hugr-node spec 059)

- **Step 2 waits on a 503.** The bootstrap document's `503` with `Retry-After` is retried in-process, with that delay,
  for up to 10 minutes. The pod is not ready meanwhile and does not exit. After that it exits as today.
- **Initialize only when told.** Step 5 creates the schema only with `catalog.initialize`. An empty catalog without it
  is an error ("the catalog has no schema and this node was not told to initialize it"). Before this spec, the first
  policy alone decided.
- **The first policy** is written only by the node told to initialize.

### What stays

- Spec 008's rollout: the canary migrates, the groups roll after it. The rollout now also holds a new build's pods that
  start outside it until the migration is reported.
- A standalone node, without an orchestrator, initializes as today: no one else races it.

## Security

- **The Lease and the status** are the operator's, in the platform's namespace; a node writes neither.
- **A node cannot claim preparation.** The node API decides from the platform's state and the pod's identity (spec
  001's TokenReview), and only the holder's document carries the flag.

## Testing

- **Unit, the node API:**
  - on a fresh platform, the first pod's document has `initialize` and the second pod is answered 503 naming the first;
  - once a heartbeat reports the schema, both are served without the flag;
  - a stale Lease is taken over;
  - during a migrating Canary, only the canary pod gets `migrate`, and a new-build pod of another group is answered
    503.
- **envtest:** two operator replicas, one Lease; two pods asking at once get one preparer.
- **hugr-node:**
  - the bootstrap e2e: a fake orchestrator answers 503 twice, and the node waits and starts;
  - a node without `initialize` on an empty catalog stops with the sentence above;
  - sqllogictest of the plan: the init step appears only with `initialize`.
- **The demo:**
  - group a with two replicas and group b start at once on a fresh install, and no node restarts;
  - exactly one node logs `first policy: written`, and the others wait for it (their 503s are counted).

## Alternatives considered

- **Initialize in hugr-init** (the Helm hook that creates the catalog's database): it would need acl's schema in Go, or
  a duckdb with acl in the hook's image. A node already holds acl's steps, and one node's turn costs seconds.
- **A lock in the catalog** (PostgreSQL advisory lock around acl's init): it is per database type, so SQL Server and
  SQLite would need their own, and it does not cover a new build arriving during a migration. The Lease does both.
- **Keep crash-looping as the wait:** it works but takes up to 5 minutes of kubelet backoff, and every status and log
  shows failures that are not failures.
- **One group or replica first by ordering Deployments:** Deployments have no order and pods no ordinal. The Lease
  needs neither.
