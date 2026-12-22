# Spec 034: the load test on Azure - people, pools, a big catalog, big data

- **Status**: accepted (2026-12-22)
- **Date**: 2026-12-22
- **Builds on**: spec 020 (the load test), 028 (the catalog changing under load), 033 (Azure storage as the user)

## Summary

Spec 020's load, run on AKS with Entra: the same clients, and three things it never had - a service's pools acting for
users, real people whose files Azure itself guards, and a policy catalog and tables of a size an organisation has. It
lasts longer than a token. It is started by hand and deletes everything it made.

## Problem

- The load has run on a laptop only, with Keycloak, 15 readers and small tables. Its numbers are the laptop's.
- Pools (duckdb-acl 223) and storage as the user (228, tresor 061-064) were checked one statement at a time. The
  danger of a pool is in neighbours: one user's rights or secrets in another's statement, under concurrency.
- A session outliving its token was checked with two sessions, a pool across a renewal on Entra not at all.
- The policy catalog's scale (duckdb-acl 147: 30,000 objects, 1,000 roles) was measured on one process, never on
  several nodes over PostgreSQL with clients working.

## Design

### The cluster

`test/load/run.sh aks`, on the cluster `test/demo/run.sh aks up` makes; its resource group, its Entra apps and its
`down` / `leftovers`. Three node pools, so that the clients and the sources do not take the platform's CPU:

| Pool | VMs (4 vCPU, 16 GB) | Holds |
| --- | --- | --- |
| platform | 1 | the operator, the fronts, tresor-server, the policy catalog's PostgreSQL |
| nodes | 2, growing to 5 (`D4ds_v6`) | the hugr-node pods, one node a VM: `users` 1..2, `etl` 0..1; more after the expansion |
| load | 2 | the sources, the clients, the collector |

**The nodes' disk** (the owner, 2026-12-22): a node that runs out of memory spills to disk, so its VMs have a local NVMe
disk, and the pool an ephemeral OS disk on it: the spill volume, an `emptyDir`, is there. The first stand's VMs had none,
and a node spilled to the network's OS disk. A step measures the volume before the load and fails when it is elsewhere.

That is 12 vCPU of the family Dsv6 (quota 32) and 8 to 20 of Ddsv6, whose quota is 10 until it is raised to 20. The
small stand (`LOAD_SIZE=small`: 2 VMs, 8 vCPU) checks behaviour, and its numbers are not kept.

### The cluster is expanded under load

As an administrator does when a group has outgrown its machines, without stopping anybody:

1. The load is at 4 times its base; `users` is at its `max` of 2 and full. New clients wait or hear "no node".
2. **More machines**: the cluster autoscaler of the pool `nodes` is let up to 5 VMs. Nothing starts yet: the group is
   bounded.
3. **A larger group**: the plan's `maxNodes` and the `max` of `users` are raised to 4. The orchestrator asks for the
   nodes, their pods are pending, Azure adds the VMs, the nodes load their extensions and the policy, and the front
   seats clients on them.
4. **Larger limits**: the resource group `users` is altered - more sessions, more memory - while its statements run.
5. The load stays 10 minutes on the larger cluster, then falls to its base: the surplus nodes drain, end, and their
   VMs go.

Measured: from the raised `max` to the first statement on a new node, split into the VM, the pod's start and the
node's; the sessions a node, before and after; the throughput against the nodes' number. No session is lost by growing
or by shrinking, no statement fails, and the old nodes' answers do not slow while the new ones read the big catalog.

### A person's own tools

The owner, 2026-12-22: DBeaver at the cluster, signed in both ways. `run.sh aks desk` makes a public client in Entra for the
browser's sign-in and a native user (`CREATE USER`, its password in the run's secrets), checks the native one through the
front - and that a wrong password is refused - and forwards the front to this machine. By hand, in DBeaver, each way: the
sign-in, the tree over the big catalog and its time, a query, an edit, an export; as the administrator the Access control
folder. The web console is looked over the same way, signed in at Entra as the administrator: the fleet while the load runs
and the group grows, the policy with 2,000 roles, the big catalog, the audit, tresor's pages, the SQL page. What is slow,
wrong or unclear goes into the report. Both are reached at Azure's load
balancers, as people reach a real platform, open to one address alone (`loadBalancerSourceRanges`): services of the
stand's own, since `platform.spec.front.serviceType: LoadBalancer` opens the front to every address - a finding.

### Who the clients are

| Client | Principal | New |
| --- | --- | --- |
| Flight, JDBC, the metadata browser, dbt over quack | the load's applications in Entra | the IdP: app roles instead of a realm |
| quack | an application; a person | a person past the token's end |
| pools: Go `aclpool`, Python `hugr-acl`, Java `acl-jdbc` | one service, for the applications and the people | all |
| people over Flight | the owner and two test users of the tenant, `hugr-load-1` and `-2` | all |

- **A slice by role.** An Entra application's token carries no `region`. The regions are roles (`load_eu`, `load_us`).
- **People.** Only a person's token can be exchanged for the storage's. They are signed in once, by the owner, each in
  an az profile of its own; the run takes tokens from those profiles and never sees a password. A token goes to the
  clients through a Secret of the run's namespace, refreshed before its end, gone with the stand.
- **A pool's check is in every answer.** Each statement returns who it ran for (`acl_claim`, a row only that user has,
  a file only that user may read), and the client compares. Neighbouring statements on a connection are for different
  users.

### The big catalog

One virtual catalog `big` beside the load's own, over the sources' PostgreSQL and the DuckLake:

- **20,000 objects**: 14,000 tables, 4,000 views, 2,000 table functions, in 200 schemas, 10 to 40 columns each. The
  tables exist physically and hold a few rows; the clients read them at random, most of them cold.
- **2,000 roles.** About 50 are held by the clients: a principal has 1, 10 or 40 of them. The others are held by
  nobody, as in an organisation, and still have their grants: a catalog grant with a row filter, and 10 object grants
  with column lists and masks each. That is 20,000 object grants.
- Written once before the load, the catalog grants before the objects (147: afterwards each costs seconds), in chunks;
  how long it took is in the report.
- The browsers list it whole, by schema and by table; `duckdb_functions()` once per session.

### The catalog changes while it is read

From the first step to the end, beside dbt's own tables. Spec 028's administrator becomes four, each with its own
pace:

| Change | Pace | Expected |
| --- | --- | --- |
| a grant given to a held role, then revoked | every 30 s | the holders see it, and lose it, within 5 s; the time is measured |
| grants, masks and row filters of roles nobody holds | 1 a second | the clients' latency does not move |
| tables and views published, altered (a column added), renamed, dropped in `big` | 1 every 5 s | listed and readable within 5 s; a dropped one refused by name |
| 500 objects published at once, a source attached and detached | every 10 min | the listings go on; no statement fails on a policy that moved |

The changes go through two nodes at once, so that writers meet (a serialization conflict is retried, never shown to
the administrator). Each step of the load also runs its first two minutes with no change: the difference is the
changes' price. At the end `acl_check_catalog` finds nothing.

### Watching it: OpenTelemetry

The demo's collector (spec 018) receives everything, keeps its files, and sends it on to Application Insights by its own
exporter: logs, traces and metrics land in a Log Analytics workspace. It writes with the connection string, an ingestion
key that reads nothing: in the run's state and one Secret of the collector's, ended with the telemetry's group. Azure's
newer way, OTLP with a workload identity and no key, needs an Azure Monitor workspace, ingestion rules and one more
provider registered in the subscription: left for later.

- **logs**: acl's decisions, tresor's and tresor-server's audit, the orchestrator's; the pods' own logs;
- **metrics**: acl's, tresor's, tresor-server's and the orchestrator's counters. The pods' CPU and memory and the
  clients' own latencies per class are the run's (`usage-*.log`, the report), not Application Insights';
- **traces**: the clients send a `traceparent`, so one slow or refused statement is followed from the client through
  the front and the node to tresor-server; statements' profiles are sampled.

One workbook comes with the test (`test/load/workbook.kql`): statements and refusals by node, the refusals' words, the
sessions, the rewrite's time, the policy's version, the statements followed, tresor's events, the nodes, what was lost.

A node takes the collector's address at its start only, so the groups are restarted after the profile names it, and
the load does not start until every node has reported (on 2026-12-22's stand none had, and tresor's own events were
lost). Audit runs at `decisions` in the steps; the long stage runs ten minutes at `all` and ten at `off`, for the
audit's price.

The telemetry's resources are in a group of their own, `hugr-platform-load-telemetry`, so that a run can be looked
into after its stand is gone; a daily cap bounds what is ingested, and `run.sh aks telemetry-down` deletes the group.
It is deleted as the stand is, only later: once the report is written and the run looked into. `leftovers` names it
until then. The collector's files and the report are also copied to `~/.cache/hugr-platform-load/<run>` before the
stand's deletion.

To be proven on the small run, before the full one: acl's cumulative counters and histograms arrive right; how late a
record is.
The verdicts are never taken from there, but from the collector's files: ingestion may be delayed or capped.

### The big data

TPC-H, made in the cluster by duckdb's `tpch`, so nothing is uploaded:

| Where | Size | What for |
| --- | --- | --- |
| DuckLake on the storage account (ADLS) | scale 100: `lineitem` 600 million rows, partitioned by month | aggregates, joins, scans stopped by LIMIT or cancelled |
| PostgreSQL | scale 10: `lineitem` 60 million rows | pushdown, joins with the DuckLake |
| `people/<person>/` on ADLS | about 200 parquet files and 60 million rows for each person | reads as the user: by mask, many files, long |
| `people/shared/` | the same, all three may read | the same file by several people at once |

Sizes are options (`LOAD_SF`, `LOAD_PG_SF`). Every query class has its answer computed once by the loader and
compared, as in 020. Two classes are made to exceed a node's memory (a sort, a large aggregate) and must spill or be
refused by the group's limit, never take the node down.

### The run

1. **One of each**: every client alone, a minute; every refusal a principal must get. The load does not start on a
   failure.
2. **Steps**: the clients' number at 1, 2 and 4 times the base, 10 minutes each, after a warm-up; at 4 times, the
   expansion (above). Base: 16 Flight readers, 4 JDBC, 6 quack, 3 pools of 8 connections, 3 people with 2 sessions
   each, 2 browsers, 1 dbt.
3. **Long**: 100 minutes at the base. Every token ends within it: Flight sessions and pools go on, a quack client is
   told to connect again and does.
4. **Events**, during the long stage's second half, five minutes apart: a rolling restart of `users`; a node drained
   by hand; a revoke of a held grant and of a secret's use; one tresor-server replica restarted; a node's pod killed
   (the last: its sessions break, and only they may).
5. **The accounts**: the audit against the clients' records, the leftovers, the deletion.

### What the last run left unchecked

The stand of 2026-12-22 (spec 033, hugr-node spec 067) proved a session's renewal for one person. What it did not see
is checked here by name, each a line of the report:

| Not seen then | Here |
| --- | --- |
| a pool acting for a person across the renewal of the person's token, and of its own | the long stage, the three pools: files read before, during and after |
| quack on Entra past the token's end | the person's quack client: `… has expired - connect again`, the rest of its session works, it reads after connecting again |
| tresor's own `session_grant` record with the detail `renewed` | in the collector, one for each renewal, paired with tresor-server's by time and principal |
| a file opened with the access just revoked, the read repeated with the new one | reads of 200 files run across every renewal; the repeats are looked for in tresor's records - if none fell so, the report says that |
| two people and one file: the second refused after the first has read it, on the same node | stage 1, and all through the load (`people/<person>/`) |
| a statement longer than the storage token's life | one slow read of over an hour in the long stage: the answer is written down, whatever it is (the docs call it a limit) |
| a person's role taken away in Entra | in the events: the next token has no role, the session's renewal with it is refused |

### It passes when

- no answer holds another principal's row, file or secret - one such answer fails the run at once;
- no error but the refusals expected, a quack client's after its token, and the killed node's sessions;
- after a revoke no statement begun later than 5 seconds is answered by the old right;
- the nodes' memory outside duckdb's pool does not grow over the long stage (its last third against its second);
- `acl_otel.healthy` stays 1 on every node, with no record dropped but at level `all`;
- tresor-server's audit pairs up: a grant obtained for a renewal, the older revoked, none live after the clients
  leave;
- `check_no_secrets` finds nothing, the people's tokens included - in the collector's files and the results as well;
- `leftovers` names nothing but the telemetry's group.

Latencies, throughput, the time to list the big catalog and to write it have no threshold in the first run: they
become the baseline, in this spec.

### What the small stand found

2026-12-22, two VMs, nodes of 2 GiB, 2,000 objects and 200 roles. Its latencies are not kept.

| Found | Where it goes |
| --- | --- |
| a grant took 10 s and 20 s of CPU once a group's sources are a list: every role's rights computed for its note | hugr-node spec 068 (PR #98) |
| Go's pool could not ask Entra for a scope | acl-clients PR #54 |
| dbt's service account reads no file by its own secret on Entra: tresor gives a session's grant to people only, and Entra marks an application's token as a service's (`idtyp`); Keycloak's was not marked | open: the owner's decision |
| each session of a service leaves a warning, `session_grant error: the service refused a delegation grant` | open: tresor's |
| three pools acting for two people and four services: no answer of another's, a file of another's refused by the storage | as designed |

## Security

- The two test users have no role in the tenant or the subscription, and are deleted with the last stand. Their
  passwords are the owner's: the run neither sets nor sees one.
- The storage decides what a person reads: ACLs on `people/<person>/`, no data role on the account.
- A person's token lives in the run's state (0700) and one Secret; never in a log, an argument or an image.
- The nodes' own secret covers the DuckLake's container only, not `people/`: an answer from there is the person's
  right.

## Testing

- The generators' new classes and the pools' comparison: unit tests against the fake server, among them a server that
  answers for the wrong user - the client must fail.
- Everything new is worked out on AKS, on the small stand (`LOAD_SIZE=small`: 8 vCPU, within today's quota; 2,000
  objects, 200 roles, scale 1): Entra, the storage, the exchange of tokens and Application Insights are nowhere else.
  The full run follows on a stand of its own.
- Spec 020's run on minikube stays as it is, with none of this.

## Alternatives considered

- **Keycloak on AKS**: spec 020's principals unchanged, but no person's access to Azure storage - the reason for
  Azure.
- **Applications in place of people**: Entra exchanges On-Behalf-Of for a person's token only.
- **Azure Database for PostgreSQL** for the policy catalog: closer to an installation, and another source of noise in
  the first baseline. Later.
- **All 20,000 objects as views over one table**: cheap to make, and it would not test the sources' own catalogs.
- **Grafana, Loki, Tempo and Prometheus in the cluster**: the same on every cloud, but one more thing to run on the
  stand, taking its memory, and gone with it.
