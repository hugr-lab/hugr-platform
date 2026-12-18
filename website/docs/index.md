---
slug: /
---

# The hugr platform

The hugr platform runs DuckDB nodes under access control on Kubernetes. Each node runs DuckDB with duckdb-acl. People
and tools reach the nodes through one address, and every statement is judged by the policy, under the person's own
token.

The platform is installed into one namespace of a cluster by its Helm charts. A Kubernetes operator, the
orchestrator, runs it there.

## The parts

```mermaid
flowchart LR
  clients["People and tools<br/>DBeaver, JDBC, duckdb CLI, dbt, Python"]
  browser["A browser"]
  idp["IdP<br/>Keycloak or Entra"]

  subgraph ns["The platform's namespace"]
    front["Front<br/>Flight SQL 32010, quack 9494"]
    operator["Orchestrator<br/>the operator: node API, webhook, console"]
    nodes["Node groups<br/>hugr-node pods"]
    store[("Extension store<br/>ReadWriteMany volume")]
  end

  catalog[("Policy catalog<br/>PostgreSQL")]
  tresor["tresor-server<br/>secrets"]
  sources["Extension sources<br/>core, community, hugr, kista"]
  data[("Data sources")]
  otel["Telemetry destination<br/>OTLP"]

  clients -->|connect| front
  front -->|"every call on its node"| nodes
  browser -->|console| operator
  browser -->|sign-in| idp
  operator -->|"a person's actions, Flight SQL"| nodes
  nodes -->|"entry, heartbeat, policy notices"| operator
  operator -->|fetch, verify| sources
  operator -->|re-signed files| store
  store -.->|read-only mount| nodes
  nodes -->|policy, profile| catalog
  nodes -->|"logins, secrets"| tresor
  nodes -->|workload identity| idp
  operator -->|"signing key, source credentials"| tresor
  nodes --> data
  nodes -.->|acl-otel| otel
  operator -.->|audit| otel
```

- **The orchestrator** is this repository's Kubernetes operator. It builds each node group's pods and answers a
  node's entry and heartbeat. It relays the policy notices between the nodes, keeps the extension store and serves
  the console. It decides nothing for the nodes, and it holds no policy and no secret. See [Concepts](./concepts.md).
- **The node groups** are pools of [hugr-node](https://github.com/hugr-lab/hugr-node) pods (the image
  `ghcr.io/hugr-lab/hugr-node`). A node is DuckDB with `hugr_node`, which carries duckdb-acl, the tresor client and
  acl-otel. A group is a `HugrNodeGroup` resource: how many nodes, of which size. See
  [Running a platform node](./node/node.md) and [Node groups and the cluster profile](./node/cluster.md).
- **The front** is the clients' one address. It serves Flight SQL on 32010 and quack on 9494. It keeps no table of
  sessions: a connection stays on the node that seated it. When a node answers that a principal belongs to another
  group, the front seats the connection there. See [The front](./connect/front.md).
- **The console** is the platform's web interface, served by the operator. A person signs in at the IdP. Every
  action on a node carries that person's token, so duckdb-acl judges it. It mounts tresor-server's and kista's
  consoles. See [The console](./console.md).
- **The policy catalog** is a PostgreSQL database (18 or later) that every node opens. It holds the policy, the
  cluster profile and the resource groups, and these are changed with SQL on any node. The install Job `hugr-init`
  creates the database and its login. See duckdb-acl's
  [policy catalog](https://hugr-lab.github.io/duckdb-acl/policy-catalog/).
- **tresor-server** is the secrets service. It holds every credential the platform uses: the catalog's login, the
  sources' secrets, the doors' secret, the extension store's signing key. See
  [tresor-server](https://hugr-lab.github.io/tresor-server/).
- **kista** is an extension repository. It is optional: when the platform has one, it is one more source for the
  extension store, and the console mounts its console.
- **The extension store** is a ReadWriteMany volume. The orchestrator fetches each extension from its sources and
  verifies it as duckdb's `INSTALL` does. It then re-signs the file with the platform's key and writes it into the
  store. Every node mounts the store read-only, as its only extension directory.
- **The IdP** (Keycloak or Entra) signs the people in. The nodes log in to tresor with a workload identity, federated
  from their ServiceAccount, so a node holds no credential of its own. See [Identity](./install/identity.md).

tresor-server, kista and the catalog's PostgreSQL are products of their own. The umbrella chart `hugr` takes each by
its address, or runs a light one of its own when asked. See [Installing the charts](./install/charts.md).

## Where to start

- **To install a platform:** [Requirements](./install/requirements.md), then [Installing the charts](./install/charts.md)
  and [Identity](./install/identity.md).
- **To connect to one:** [The front](./connect/front.md), then the client: [DBeaver](./connect/dbeaver.md),
  [JDBC](./connect/jdbc.md), [the duckdb CLI](./connect/duckdb-cli.md) or [Python](./connect/python.md).
- **To run an ETL pipeline:** [dbt on the platform](./etl/dbt.md).
- **To understand how the parts fit:** [Concepts](./concepts.md).

The policy itself (virtual catalogs, grants, roles) is duckdb-acl's SQL, described on
[duckdb-acl's site](https://hugr-lab.github.io/duckdb-acl/concepts/).
