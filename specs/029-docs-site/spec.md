# Spec 029: the platform's documentation - one site for the platform and its node

- **Status**: draft
- **Date**: 2026-12-17

## Summary

The platform has no user documentation. What exists is this repository's README (324 lines: install, tresor, the
doors' secret, token exchange, the extension store) and hugr-node's `docs/` (the node, groups and the cluster profile,
federation). This spec makes one documentation site for both, published from this repository to
`https://hugr-lab.github.io/hugr-platform/`. The node's pages are written in hugr-node, next to the code they describe,
and the site takes them from the hugr-node release the umbrella chart pins. hugr-node's README links to the site.
duckdb-acl's and tresor-server's own sites are linked rather than copied.

The owner, 2026-12-17: the platform's user docs and the ETL/dbt docs go into the release, before duckdb-acl's
(duckdb-acl RELEASE-PLAN 5.1b); «возможно стоит сделать объединенную документацию со ссылками с hugr-node».

## Problem

Someone installing the platform has to piece it together from:

- this README;
- hugr-node's `docs/*.md`, which are read on GitHub, with links that only work there (`docs/cluster.md` links a
  `lineage.md` hugr-node does not have);
- duckdb-acl's site, written for an open node the operator runs alone, not for a node the platform runs;
- tresor-server's site;
- the demo's scripts.

Nothing tells them, in order:

- what to install;
- how to set up the IdP;
- how a person connects (DBeaver, JDBC, the duckdb CLI, dbt) through the front;
- how an ETL pipeline is laid out on the platform.

The working dbt example (`test/load/dbt`, spec 020) is a test fixture, not something a reader would find.

## Design

### Where it lives

- **`website/` in this repository.** A Docusaurus site, the same look as duckdb-acl's, tresor-server's and acl-otel's
  sites: their `custom.css`, the org site's navbar and footer.
- **Published at `https://hugr-lab.github.io/hugr-platform/`** by `pages.yml`:
  - on a push to `main` that touches `website/` or the chart's pinned node;
  - on a release tag;
  - by hand.

  The repository's Pages are switched on once, with GitHub Actions as the source. That is a repository setting, so the
  owner does it.
- **One version at first: `main`'s.** Per-release versions, as duckdb-acl makes them from its tags, come once two
  releases have docs (follow-up).
- **GitHub Pages only.** The hugr-lab.com copy that duckdb-acl also builds is a follow-up, if wanted.

### The node's pages come from hugr-node

hugr-node keeps `docs/node.md`, `docs/cluster.md` and `docs/federation.md`. A node change edits them in the same PR,
as now.

The site's build takes them from the hugr-node tag that `charts/hugr/values.yaml` pins (the image's tag):

1. `scripts/docs/node_docs.sh` reads the tag and fetches `docs/` at that tag with a shallow clone.
2. It copies the files into `website/docs/node/`. That folder is gitignored and generated.
3. It gives each page a `custom_edit_url` front matter pointing at hugr-node's file.

So:

- the site describes the node the chart installs;
- the re-pin PR, which every node release already brings, is the PR that changes the node's pages;
- its docs build is the gate on them.

The node's pages link each other by relative path, which Docusaurus resolves as it is. A link that leaves them names a
URL. `onBrokenLinks: throw` fails the build on one that does not resolve, like the `lineage.md` link today, which
hugr-node fixes in its next PR.

hugr-node's README says where its user docs are read: the site's "The node" section.

### What is linked, not copied

| Topic | Where it stays |
| --- | --- |
| The policy's SQL (`CREATE VIRTUAL …`, `GRANT`, the `platform` catalog) | duckdb-acl's site |
| A client's general setup (the DBeaver plugin, ADBC, quack) | duckdb-acl's `clients/` pages |
| tresor-server's configuration (issuers, token exchange) | tresor-server's site |
| acl-otel's export | acl-otel's site |

The platform's pages say what is the platform's (the front's address, the console's client, the door's secret) and
link the rest. duckdb-acl's and tresor-server's footers link the platform's site: small PRs there.

### The pages (the first cut, for the release)

1. **Introduction**
   - `index`: what the platform is and its parts, with one picture:
     - the operator;
     - the node groups;
     - the front;
     - the console;
     - the policy catalog;
     - tresor and kista;
     - the extension store;
     - the IdP.
   - `concepts`:
     - a node group and its three faces (a pool here, a resource group and a profile in the catalog);
     - the entry and the heartbeat;
     - the policy notices;
     - who holds what: credentials in tresor only, policy in the catalog only.
2. **Install**
   - `install/requirements`:
     - Kubernetes;
     - cert-manager and its csi-driver;
     - PostgreSQL for the policy catalog;
     - an IdP (Keycloak or Entra);
     - tresor-server, the umbrella's or the organisation's;
     - sizing from the load test (spec 020), as measured.
   - `install/charts`:
     - the umbrella `hugr` against `hugr-platform`;
     - the values, walked through;
     - `hugr-init`;
     - the doors' secret;
     - the first policy and the first administrator;
     - verifying the signatures.
   - `install/identity`:
     - Keycloak and Entra;
     - the nodes' principal;
     - the console's client;
     - token exchange for tresor and for sessions (spec 019);
     - the claims a person's roles come from.
   - `install/upgrade`:
     - the CRDs first;
     - the nodes rolled out by the operator (spec 008);
     - a catalog migration: one node migrates, the others wait (spec 026).
3. **The console**
   - signing in;
   - groups, scaling and the plan;
   - the extension store and its sources;
   - the policy pages;
   - a source's cache reset scripts;
   - the SQL page.
4. **Connecting**
   - `connect/front`:
     - the front's addresses (quack 9494, Flight 32010);
     - what is sticky and why;
     - `wrong_resource_group`.
   - `connect/dbeaver`:
     - the plugin from the update site, or its release zip offline;
     - a connection to the front: host, port, the console's client, the group;
     - the console's card (next spec) is this page's short form.
   - `connect/jdbc`, `connect/duckdb-cli` (quack), `connect/python` (ADBC): the platform's part each, and a link to
     duckdb-acl's page.
5. **ETL with dbt** (duckdb-acl RELEASE-PLAN 5.1b), from the working example `test/load/dbt`. Its files are linked at
   the release's tag, and the snippets are trimmed from them.
   - `etl/dbt`:
     - dbt-duckdb through the front;
     - `quack_connect.py`, each cursor `CONNECT`ed so reads and writes run on the node;
     - `threads: 1` and why;
     - the models in the platform's names (duckdb-acl spec 113);
     - the ETL role: alias schemas with `create` / `drop` on the main catalog;
     - a group `etl` whose source set is not lazy.
   - `etl/layouts`:
     - sources, staging and marts all in the platform;
     - staging in PostgreSQL and marts in DuckLake, or everything in DuckLake;
     - loading S3 files in the user's context (duckdb-acl spec 207: a grant `AS USER`, a view on `acl_user_call`, the
       user's secret in tresor);
     - cache reset scripts for the sources dbt writes (spec 025, duckdb-acl spec 218).
   - `etl/debugging`:
     - the tracing mode (duckdb-acl spec 222):
       - the `trace` cap on the ETL role's main grant;
       - `SET SESSION TRACE FOR n MINUTES` in `on-run-start`;
       - reading `platform.traces`.
     - lineage: `acl_lineage_job` per model and an OpenLineage receiver, linking acl-otel.
   - Needs hugr-node v0.6.4, the re-pin to duckdb-acl 53209d7, for the tracing part.
6. **The node** (from hugr-node): running a node, groups and the cluster profile, another platform as a source.
7. **Operations**
   - observability:
     - the telemetry destination;
     - the orchestrator's audit and counters;
     - acl-otel's from the nodes.
   - scaling and drain;
   - backups: the policy catalog's database and tresor's store.
8. **Reference**
   - the `HugrPlatform` and `HugrNodeGroup` fields;
   - the charts' values: generated from `values.yaml`'s comments, or linked to the file at the tag, whichever stays
     correct without a second copy.

This README becomes the repository's front page:

- what the platform is;
- a link to the site;
- building and contributing.

Its install text moves to `install/*`.

## Security

- **The pages hold no credential.** Every value in an example is a placeholder or the demo's. The demo's realm's test
  passwords are never copied in. A page shows where a secret is made (tresor, `hugr-init`), never one.
- **What gets published.** The site is public, as the repositories are. `pages.yml` publishes only `website/build`,
  with `contents: read` and the Pages permissions it needs. Those are `pages: write` and `id-token: write`, on the
  deploy job only.
- **The node's docs are fetched by tag, never by branch.** The site builds what a release published. A moved tag would
  move the docs too, and hugr-node's tags are not moved.

## Testing

- **`docs-build.yml` on PRs** that touch `website/`, `scripts/docs/` or the chart's pinned node:
  - `npm ci`, the node's pages fetched, `docusaurus build`;
  - `onBrokenLinks: throw`, `onBrokenAnchors: throw`;
  - duckdb-acl's `check_docs_links.py` rule: no absolute internal links.
- **The examples are the tested ones.** The dbt pages' snippets are trimmed from `test/load/dbt`, which the load test
  runs. The install values are trimmed from `charts/*/ci/example-values.yaml`, which `make chart` lints and renders. A
  page names the file each snippet comes from.
- **Read through once, on a fresh cluster:** install by the pages alone (kind, the demo's IdP), then connect DBeaver and
  run the dbt example by the pages. Every place the pages were not enough is fixed before the release.

## Alternatives considered

- **Move hugr-node's docs here.** One repository for all the text, but a node change would then need a second PR here
  to document itself, and the docs would describe `main`'s node rather than the pinned one. Fetching by the pinned tag
  keeps the docs with the code and the site with the release.
- **The site in hugr-node, beside its extension repository on Pages.** The node is one part of the platform: install,
  the console, connecting and ETL are the platform's, and its chart pins the node, not the other way round.
- **Into duckdb-acl's site.** duckdb-acl is the open node, MIT, usable without the platform. Its site stays about that.
  The platform's site links it.
- **Versioned from the first day.** Docusaurus versions need a docs snapshot per release. There is one release with
  docs, so there is nothing to choose between yet.

## Follow-ups

- Per-release versions, once two releases have docs.
- The hugr-lab.com copy, if wanted.
- The console's "connect from DBeaver" card (its own spec), linking `connect/dbeaver`.
- An OpenLineage receiver in the demo, so the lineage section shows a run's DAG rather than only telling how to set it
  up (duckdb-acl RELEASE-PLAN, with 5.1b).
- The `trace` records read across nodes in the console (duckdb-acl spec 222's follow-up).
