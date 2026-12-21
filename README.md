# hugr-platform

The orchestrator of the hugr platform: a Kubernetes operator. It deploys the platform's node groups, is the place a
node starts from and reports to, and decides nothing for the nodes.

- **The node groups.** `HugrNodeGroup` is a pool of nodes, edited with standard tooling (the console, `kubectl`, the
  Azure Managed Application, GitOps) and checked against the installation's plan. The operator builds and scales its
  pods.
- **The entry.** A node presents its ServiceAccount token and is answered with its bootstrap document: pointers,
  never a secret.
- **The heartbeat.** Each node reports its state, and a lost node is an expired Lease. A group's status says who has
  applied the profile, who needs a restart, what fails on its nodes (a boot script awaiting its retry, a source a
  script holds detached: `ProfileHeld`) and who is gone.
- **The policy notices.** A node that writes the policy reports the version it made, and the orchestrator tells the
  platform's other nodes, which read what changed from the policy catalog at once instead of polling it every second
  (spec 023, duckdb-acl spec 213). A notice is a version only, never what changed.
- **A client of the nodes.** With an identity of its own, through SQL like any principal, reading only (provided for;
  it comes with the console).
- **Its own audit.** What it does and refuses (the console's sign-ins and writes, changes made with `kubectl`, its
  autoscaling, rollouts and upgrades, the nodes it refuses) goes to the platform's telemetry destination as OTLP
  records shaped like acl-otel's, with counters (spec 022).

What the orchestrator does not hold:

- the cluster profile, the policy and the resource groups: these live in the policy catalog, changed with SQL
  (`ACL CLUSTER …`, `CREATE RESOURCE GROUP …`) on any node. A group's three faces - its pool here, its resource
  group and its profile there - are joined by its name;
- secrets: these live in tresor-server;
- extensions: they come from repositories speaking duckdb's protocol (duckdb's own, kista, a mirror), which the
  orchestrator fetches from, verifies and re-signs into the platform's extension store (spec 021).

When the orchestrator is down, running nodes keep running and read the policy catalog every second until it is back;
new and restarted nodes wait for it.

The node is [hugr-node](https://github.com/hugr-lab/hugr-node), and the image is `ghcr.io/hugr-lab/hugr-node`. The
platform's design and status are in the phase 1 document, and the work here goes spec by spec (`specs/`).

**Documentation:** https://hugr-lab.github.io/hugr-platform/ - installing the platform (the charts, the IdP,
tresor), the console, connecting clients through the front, ETL with dbt, the node, operations and reference. It is
built from `website/` here, with the node's pages taken from hugr-node at the release the chart pins, one version per
release (spec 029).

## Development

- `make generate manifests`, `make lint` and `make test`: the operator, its webhook, the front, the console's server.
- `make chart`: both charts linted and rendered with their example values.
- `test/demo/run.sh kind|minikube`: the platform in one cluster, with its checks (spec 004); `test/load/run.sh`: the
  load test (spec 020).
- The docs site: `scripts/docs/node_docs.sh website/docs` and `scripts/docs/clients_docs.sh website/docs`, then `npm ci` and `npx docusaurus start` in `website/`.

The work goes spec by spec (`specs/`): the owner accepts a spec before code is written.

Contributing: see [CONTRIBUTING.md](CONTRIBUTING.md) - issues first for larger changes, and a signed CLA before a
first merge.

Business Source License 1.1 (see `LICENSE`): production use is allowed, except offering it to third parties as a
hosted or managed service. Each version changes to Apache-2.0 four years after its release.
