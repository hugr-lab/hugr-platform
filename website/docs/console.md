# The console

The console is the platform's web interface: the node groups and their nodes, the extension store, the policy, and a
SQL page. You sign in at your organisation's identity provider, and the policy decides which pages you see and what
you may do there. This page walks through signing in and each part of the console.

## Where it is

The operator serves the console on every replica. The `hugr-platform` chart makes the Service `hugr-platform-console`
(port 443, https) when `console.enabled` is true, its default; point the installation's Ingress or load balancer at
it.

- **Its certificate**: the chart issues the Secret `hugr-console` for `console.dnsNames` and `console.ipAddresses`,
  from `console.issuerRef` (the organisation's issuer) or the internal CA. `console.secretName` brings your own instead.
- **Its sign-in**: `platform.spec.console` in the `HugrPlatform`:
  - `clientID`: the console's public client at the IdP;
  - `audiences.nodes`: the audience of the nodes' tokens, for the console's API and every action on a node;
  - `audiences.tresor`: tresor-server's, for the Secrets page and the SQL page (required);
  - `audiences.kista`: kista's, for the Extensions page (optional);
  - `scopes`: asked at sign-in besides `openid` and `profile`;
  - `links`: telemetry and lineage backends the console links to (see [Cluster](#cluster)).

How to register the console's client at Keycloak or Entra is on the [Identity](./install/identity.md) page.

## Signing in

1. Open the console's address and click **Sign in**. The IdP's page signs you in (authorization code with PKCE).
2. The console keeps your token in this browser tab's memory only. Closing the tab signs you out there; a reload signs
   you in again through the IdP's session.
3. The console asks a node `platform.console_info()` with your token. Its answer (your bundles, and the platform views
   and functions you may use) decides the menu. Your bundles are listed under your name.

You may see instead:

- **No node answers**: the console learns your rights from a node, and none answers. It shows no page until one does.
  **Try again** asks again. The cluster's own state is in Kubernetes meanwhile:

  ```sh
  kubectl get hugrnodegroups -n <namespace>
  kubectl describe hugrnodegroup <group> -n <namespace>
  kubectl get leases -n <namespace>
  ```

- **The nodes refuse your sign-in**: the IdP signed you in, but the nodes do not accept the token. The policy names no
  client for it, or your account is not one the client takes. The policy's administrator can tell which.
- **Nothing here for you**: your rights open none of the console's pages.

The console reaches the nodes of your resource group, like any client: a node serves only its group's principals,
administrators included. To work with every group's nodes, a role of yours must be bound to every group's resource
group. The first policy binds `platform_admin` to the groups installed with it; for a group made later, use **Bind
roles** on its page ([A group's page](#a-groups-page)).

**Sign out** ends the console's sign-in in this browser.

## Who sees what

Every page and action is offered by what the node answers for you, and checked again by the operator (for a
Kubernetes write) or by the node (for its own actions).

| Page or action | Needs |
| --- | --- |
| Fleet, a group's page, a node's page, Cluster, Repositories | `observe` |
| A node's sessions and its audit events | `observe` |
| End a session, drain or resume a node, set a session's tracing | `operate` |
| Scale, restart, make, change or delete a group; a node's logs; change the profile, a group's sources or the extension sources; refresh a source | `cluster` |
| The policy pages | the policy views you read |
| Write grants | the right to call `check_grant` (the editor is offered with it); the node judges each write |
| Write resource groups, session and user context scripts, cache reset scripts, a group's place in the policy | `policy` |
| SQL | any of the pages above |
| Secrets, Extensions | tresor-server's and kista's own answer |
| Connect | nothing: everyone signed in |

`passthrough` gives what `cluster` and `policy` give here. The first policy's `platform_admin` holds `cluster`,
`policy` and `passthrough`. The bundles are duckdb-acl's: see its
[platform catalog](https://hugr-lab.github.io/duckdb-acl/platform-catalog/).

## The Fleet: groups, scaling and the plan

**Fleet** lists the platform's node groups. A page reads when it opens and when you click **Refresh**; nothing polls
in the background.

The summary shows the nodes ready, the plan (nodes running against `plan.maxNodes`), the sizes the plan allows, and
whether the orchestrator's audit export is healthy. Each group's row shows:

- its name and size;
- its nodes: ready, starting, and why a node does not start;
- its scaling: a number of nodes set by hand, or a range with the autoscaler's last decision and its reason;
- the resource group it serves, and "not in the policy" when the policy does not have it;
- the cluster profile's version it should run and how many nodes applied it;
- its status.

With `cluster`, each row has **Scale** and **Restart**, and the page has **New group**.

### Scale

- **Manual**: set the number of nodes. The dialog says how many the plan allows for this group (`plan.maxNodes` less
  what the other groups keep). Past the plan, the operator's webhook refuses the change and the dialog shows its reason.
- **By its load**: set the minimum, the maximum and the idle time in minutes. The group grows when every node is under
  load, drains a node when the load fits in fewer, and stops a node once it has had no session for the idle time. With
  a minimum of 0 it stops when nobody uses it and starts on the first client. The policy's default group keeps one node
  whatever its minimum. The plan counts an autoscaled group at its maximum.
- A maximum below the nodes running stops the extra nodes at once: each drains first, and its sessions end after the
  group's drain time.

See [Scaling](./operations/scaling.md) for how the autoscaler decides.

### Restart

**Restart** replaces the group's nodes one at a time. Each drains first: new clients go to the group's other nodes, and
open sessions keep working until the node stops.

### New group

**New group** makes a `HugrNodeGroup`. It is offered when the console can issue the new group's door certificate
(the chart's groups' way, the csi-driver).

- **Name**: lower-case letters, digits and `-`, starting and ending with a letter or a digit, at most 36.
- **Size**: one of the plan's sizes. **Nodes**: within the room the plan has left.
- **Identity's client id**: an identity the IdP already has, which trusts the subject the dialog shows
  (`system:serviceaccount:<namespace>:hugr-node-<name>`). The console makes none.
- **Resource group**: empty means the group's name.
- **Drain, seconds**: 0 to 86400, 300 by default.
- **Open the quack door beside Flight**: needed for quack clients, the duckdb CLI, dbt and the SQL page.

Its nodes start once the group is made, and serve nobody until the policy has the group's resource group: add it from
the group's page.

## A group's page

A group's page shows its nodes, one row each: state, the age of its heartbeat, sessions, the pod's memory against its
size's limit, the quack seats left, and whether it admits new sessions. Under them:

- **Change** (size, drain time, the quack door) and **Delete** (`cluster`). A change replaces the nodes one at a time,
  each drained first. Delete asks for the group's name; its nodes drain and stop, and the policy keeps the resource
  group.
- **Identity**: the group's ServiceAccount, the subject the IdP sees, its IdP client id, the tresor host its nodes log
  in to, and the name its doors answer as (`hugr-node-<group>.<namespace>.svc`).
- **Policy**: whether the resource group is in the policy, and the roles bound to it (`policy`):
  - **Add to the policy**: the resource group with no limits, the roles you pick, and optionally the default-group
    mark;
  - **Bind roles**: more roles;
  - **Limits and roles**: the resource group's own dialog (see [Resource groups](#resource-groups));
  - **Remove from the policy**: refused while another group serves it or while it is the default group. Every node
    that serves it drains itself.
- **Sources**: the sources the group's nodes attach (its source set, with its lazy marks), and what the group's roles
  read that the set leaves out. A set can follow the grants (**What its roles are granted**); any other set changes only
  when you change it. **Change the set** and **Repair** (`cluster`) run
  the node's statement when you ask. See [Node groups and the cluster profile](./node/cluster.md).
- **Bootstrap**: what a node of the group starts with: the bootstrap document the operator hands it (names and
  addresses, never a credential), then the cluster profile's items for the group, and the boot in its order, scripts
  included. With `cluster`, a boot script has **Change** and **Drop**.

## A node's page

Click a node to open its page. With `operate` it has **Drain** and **Resume**. Its tabs:

- **Overview**: the node's load report; the pod's memory and CPU, and the engine's memory (the buffer pool and the
  spill, from the load report; **By use** breaks it down with `duckdb_memory()`, which takes the policy's `meta`
  category); the pod's address, the
  Kubernetes node it runs on, its image, and when the doors' certificate expires.
- **Sessions**: each session's id, principal and roles, door, idle time, and audit and profile levels. With
  `operate`: **End session**, and the session's audit level and profile level (tracing), or Inherit to follow the
  policy's rule.
- **Sources and extensions**: the databases the node attached, its extensions and its settings, each against the
  cluster profile. Never an ATTACH string: a source's credentials are in tresor.
- **Logs**: the pod's log (`cluster`: the current container or the previous one, the last 100 or 500 lines) and the
  pod's events. A node whose boot failed restarts, and the reason is in the previous log.
- **Audit events**: the node's recent audit events. Older ones are wherever the telemetry goes.

A node that does not answer still has its page: the Kubernetes part (the pod, its events and logs) is the operator's.

## Cluster

**Cluster** shows what every node is built from, and where telemetry and lineage go.

- **The profile**: the extensions, sources, settings and boot scripts, for the cluster and per group, each with its
  version and class. A group's item overrides the cluster's of the same kind and name. Hot items apply at once;
  restart and drain items when a node restarts or drains.
- **Change the profile** (`cluster`): one form per change, written as one `CLUSTER` statement on a node, which judges
  it. A source names its secret in tresor, never a credential. An extension's source is one of the platform's sources
  (see [Repositories](#repositories-the-extension-store-and-its-sources)).
- **Integrations**: the telemetry receiver and lineage, and each node's state for them. Without a telemetry receiver,
  each node keeps only its recent events.

`platform.spec.console.links` names up to 8 backends (`telemetry` or `lineage`): a name and an https URL template in
which `{node}`, `{group}`, `{session}` and `{trace}` are filled in. The console shows "Open in `<name>`" links to them
and queries none.

## Repositories: the extension store and its sources

The nodes load extensions only from the platform's extension store. **Repositories** shows where the orchestrator
fills it from:

- **The store**: the set the groups move to, the set every group runs, and the signing key. A set that lacks an
  extension says what it lacks.
- **Sources**: each source's name, URL, keys and auth, and its last fetch. A public source has no auth. A protected
  one names a tresor secret of type `http`, shown as usable, missing, or not granted to the orchestrator.
- **Change the sources** (`cluster`): add, edit or remove a source (name, URL, keys, tresor secret). This writes the
  `HugrPlatform`.
- For a protected source, **Create in tresor** opens tresor's form for an `http` secret with the name filled in, and
  **Grant to the orchestrator** gives the orchestrator's role `use` of it. Granting needs `grant` on the secret in
  tresor; without it the page shows the role for a tresor administrator to grant by hand.
- **Signing keys**: each key, its tresor secret, when it was first seen, and whether it signs, is listed, or may be
  retired because no set needs it.
- **Sets**: each set, the groups that run it, and its extensions with their platform, source, version and fetch time.

## The policy pages

**Policy** shows the access-control policy as a node answers it under your sign-in: you see what your rights read.
Its parts:

- **Catalogs**: the virtual catalogs. A catalog's page lists its tables and views (and the declared columns of one you
  pick), keys, schemas, functions (and a function's parameters and columns), references, and its catalog, schema and
  object grants. **Check the catalog against its sources** shows what the check finds.
- **Roles**: a role's page lists its grants, what it reads in a catalog you pick and which grant decides it, its
  default claims, its administration bundles, its platform grants, its resource groups, and its session scripts.
  **What a session runs** shows, for a group, what a session of the role runs on its nodes, in the node's order.
- **Identity**: the issuers, clients and role mappings (read only).
- **Functions**: the function categories, their members and the function grants (read only).
- **Resource groups**: see below.
- **Sources**: see [A source's cache](#a-sources-cache).

### Editing

Each edit follows the same steps:

1. The dialog reads the object on a node first.
2. **Show the statement(s)** shows exactly what will run: the policy's management statements.
3. The console runs them on one node under your sign-in, one at a time, and stops at the first refusal. The node
   judges each.

The console edits:

- **Grants** (offered with `check_grant`): **Grant the catalog**, **Grant a schema**, **Grant an object**, or a grant's
  role in a table to edit or **Revoke** it. A grant has its capabilities, row filter, columns (an object grant:
  every column, these, or every one but these), masks and versions. **Check with the node** asks what the write would
  say and writes nothing.
- **Resource groups** (`policy`), below.
- **Session and user context scripts** (`policy`), below.
- **Cache reset scripts** (`policy`), below.

Catalog objects, roles, issuers, clients, mappings and function categories are written with SQL: on the
[SQL page](#the-sql-page), in the DBeaver plugin, or by any client. The statements are duckdb-acl's
[management SQL](https://hugr-lab.github.io/duckdb-acl/management-sql/).

### Resource groups

**New resource group**, or click a group's name: its limits (empty means the node's setting), its comment, whether it
is the policy's default group, and the roles bound to it. A resource group that no node group serves may be made
and dropped here. A limit applies to every session on the group's nodes, the console's own reads there too.

### Session and user context scripts

A script's dialog has two tabs. Scripts sit at three levels, and every level that has one runs, from the general to
the specific: a resource group's, a role's, and a role's grant of a resource group.

- **Session**: SQL the node runs as itself, with its full rights, on a session's connection when it opens, before the
  session's first statement. **On error**: refuse the session, or log and serve. **Try** runs it on a connection the
  node drops after, and stores nothing. Sessions opened afterwards run it.
- **User context**: SQL the node runs before every call in the user's context (a function granted `AS USER`, through
  `acl_user_call`), as the node but with the user's credentials. Keep it to `SET` and `SET VARIABLE`: it runs on every call. **On
  error**: fail the call, or log and run it.

A script runs as the node: give the `policy` bundle as you would give the node itself. Never write a credential into
one; name a secret in tresor.

### A source's cache

A node caches each attached catalog's schemas, tables and columns. A change a principal makes through acl resets
those caches on every node by itself. **Policy → Sources** has three parts:

- **Refresh on every node** (`cluster`): after a change made outside acl (a migration, an ETL tool, an `ACL NATIVE`
  statement), name the source, and optionally a schema and a table. Every node resets that cache as it applies the
  policy's next version.
- **Cache reset scripts**: what a node runs to reset a catalog's cache at each level (TABLE, SCHEMA, SOURCE) when a
  change reaches it. Pick the group whose node to read: attached catalogs are a node's own. A catalog's own script
  replaces its extension's default. **Edit** (`policy`) takes SQL in which `${database}`, `${schema}` and `${table}`
  become SQL string literals; empty resets nothing at that level; **Back to the default** returns to the extension's.
  The script runs as the node.
- **What exposes** a source: the relations, aliases and stored bodies of the policy that name it, per role.

A pipeline that changed a source outside acl can refresh it as its last step, with its own token for the nodes'
audience (a principal with `cluster`):

```sh
curl -fsS -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"schema": "public", "table": "orders"}' https://<console>/api/v1/console/policy/sources/sales/refresh
```

The body is optional; `table` needs `schema`. The orchestrator's audit records the refresh with who asked.

## The SQL page

**SQL** runs a statement on a node of your resource group, through the platform's quack door, by DuckDB running in
the page, under your sign-in. The node judges it as any client's.

- The first run loads DuckDB into the page (about 34 MB, 8 MB compressed); later runs reuse it.
- The page keeps your session on the node between runs: a `USE`, a `SET` or a transaction stays with it.
- An answer is cut at 1000 rows or 4 MiB, and the page says where. Values are shown as DuckDB writes them as text.
- Management statements are written as they are (`GRANT …`, `CREATE CLIENT …`); the node judges them by your bundles.
- With `passthrough`, `ACL NATIVE` before a statement runs it as plain SQL on the node's physical databases, refused
  nothing. Each statement takes its own. The node's audit names you.

How it gets in: the page hands tresor your token for tresor's audience, and tresor mints the door's token for you from
the doors' secret `hugr_door`. The page stores no credential. The console forwards the page's quack requests to the
front, which seats you on a node of your group. For that the installation needs:

- a group with its quack door open, in your resource group;
- `hugrInit.door.scopes` naming the console's public address, `quack:<console-host>:443`, and
  `hugrInit.door.grants` naming one of your roles or groups in tresor;
- the policy's client for tresor's exchange (`firstPolicy.clients`);
- a front certificate that names `hugr-front.<namespace>.svc`, as the chart's does.

When `hugr_door` does not serve you, the page runs nothing and says: tresor serves you no secret for
`quack:<host>:<port>`, and that the door's secret must name it in its scope (`door.scopes`) and grant you its use
(`door.grants`). See [Installing the charts](./install/charts.md).

To connect DBeaver, the duckdb CLI or a program instead, start at [The front](./connect/front.md).

## Connect

**Connect** says how to reach the platform from DBeaver, for everyone signed in. A person whose rights open no other
page lands on it.

- **The plugin**: the update site to add in DBeaver, and a link to the latest release, whose zip installs offline.
- **The connection**: the front's host and Flight SQL port, from `spec.front.address` (the chart's `front.address`).
  Without it the page says the platform does not know its public address.
- **The platform's CA**: a download of the internal CA's certificate (`/api/v1/console/ca.pem`), shown when the
  front's certificate is issued by it (the chart issues it so when it is given neither `front.secretName` nor
  `front.issuerRef`).
- **Signing in**: the clients the door advertises, read from its discovery document through the console. A warning
  says when it advertises none, and DBeaver could not sign you in.

The details are on [DBeaver](./connect/dbeaver.md).

## Secrets and Extensions

**Secrets** is tresor-server's own console, and **Extensions** is kista's, both mounted in the console. Each is listed
when that service says you may use it. Extensions needs a kista the platform names (`spec.repository.prefix`) and
`audiences.kista`.

## What the console records

Each write the console makes is in the orchestrator's audit, naming you; a group's Kubernetes object also carries the
annotation `platform.hugr.io/changed-by`. The statements it runs on a node are in that node's audit, under the same
trace. See [Observability](./operations/observability.md).
