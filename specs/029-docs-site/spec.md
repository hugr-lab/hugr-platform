# Spec 029: the platform's documentation - one site for the platform and its node

- **Status**: implemented (accepted and built 2026-12-17; the node's pages from hugr-node v0.6.5)
- **Date**: 2026-12-17

## Summary

The platform has no user documentation. What exists is this repository's README (324 lines: install, tresor, the
doors' secret, token exchange, the extension store) and hugr-node's `docs/` (the node, groups and the cluster profile,
federation). This spec makes one documentation site for both, published from this repository to
`https://hugr-lab.github.io/hugr-platform/`. The node's pages are written in hugr-node, next to the code they describe,
and the site takes them from the hugr-node release the umbrella chart pins. Each platform release is a version of the
site, with the node's pages of the node it installs; `main` is "Next". hugr-node's README links to the site.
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
- **A version per release** (the owner, 2026-12-17: «И нужны версии»). See [Versions](#versions).
- **GitHub Pages only.** The hugr-lab.com copy that duckdb-acl also builds is a follow-up, if wanted.

### The node's pages come from hugr-node

hugr-node keeps `docs/node.md`, `docs/cluster.md` and `docs/federation.md`. A node change edits them in the same PR,
as now.

The site's build takes them from the hugr-node tag that `charts/hugr/values.yaml` pins (the image's tag).
`scripts/docs/node_docs.sh <platform ref> <folder>` does it:

1. It reads the tag from the chart at that ref (`git show <ref>:charts/hugr/values.yaml`) and fetches hugr-node's
   `docs/` at the tag with a shallow clone.
2. It copies the files into `<folder>/node/`, which is generated: `website/docs/node/` is gitignored.
3. It gives each page a `custom_edit_url` front matter pointing at hugr-node's file at that tag.
4. It names the version in the section's label: "The node (hugr-node v0.6.3)".

So:

- the site describes the node the chart installs;
- the re-pin PR, which every node release already brings, is the PR that changes the node's pages;
- its docs build is the gate on them.

The node's pages link each other by relative path, which Docusaurus resolves as it is. A link that leaves them names a
URL. `onBrokenLinks: throw` fails the build on one that does not resolve, like the `lineage.md` link today, which
hugr-node fixes in its next PR.

hugr-node's README says where its user docs are read: the site's "The node" section.

### Versions

Made as duckdb-acl's `pages.yml` makes them: at build time, from the tags, with nothing committed.

- **One version per platform release.** For each release tag `vX.Y.Z` whose tree has `website/docs`, the build:
  - takes the tag's `website/docs` and `website/sidebars.ts`;
  - runs `node_docs.sh` with the tag, which adds the node's pages from the hugr-node release that tag's chart pins;
  - snapshots the result as version `X.Y.Z` (`docusaurus docs:version`).

  So a version describes what that release installs: its charts, its console, its node.
- **A pre-release tag** (`v0.3.0-rc1`) is not a version.
- **The latest release serves at the root.** `main` publishes as "Next" under `/next/`, with Docusaurus's banner for
  unreleased docs and its node's pages from `main`'s chart. A version menu in the navbar switches between them.
- **Only the latest release is indexed.** Next and older versions carry `noIndex`, since their text is nearly the same.
- **Nothing is committed for a version.** `versions.json`, `versioned_docs/` and `versioned_sidebars/` are generated
  and gitignored: the tag is the snapshot.
- **The first version is the first release with `website/docs`**, the next one. Until then the current docs are the
  only version, served at the root.
- **duckdb-acl's and tresor-server's pages are linked at their sites' roots**: their latest releases. The node's acl
  is a pinned commit, not one of duckdb-acl's releases, so there is no version to point at.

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

  **Done 2026-12-17, in part.** On minikube, installed by the load test's harness (not by the pages), with nodes of
  hugr-node v0.6.4. These steps followed `etl/debugging.md` and `etl/dbt.md` as written:
  - `ALTER GRANT … SET CAPS` with `trace` and `explain`, through the front as the load's administrator;
  - `dbt run` of `test/load/dbt` in the cluster, with `on-run-start: SET SESSION TRACE FOR 30 MINUTES` and
    `+pre-hook: SET acl_lineage_job = 'dbt.<model>'`: on a `CONNECT`ed cursor both reach the node as written. Before
    the grant, the hook was refused for the missing capability. After it, all four models passed, `landing_daily`'s S3
    files read as the user included;
  - a new quack session read its 35 records from `platform.traces`, with timings and `explained`.

  Not done by hand: installing from the pages alone, and DBeaver (a desktop application). The demo's checks cover the
  console's Connect data (spec 030).

  Found on the way: a quack client attached to a loopback host (`localhost`, a `kubectl port-forward`) speaks plain
  HTTP, and the front refuses it. Reaching the front through a port-forward needs a name that is not loopback. This
  is quack's rule, and `connect/duckdb-cli.md` says so.

## Alternatives considered

- **Move hugr-node's docs here.** One repository for all the text, but a node change would then need a second PR here
  to document itself, and the docs would describe `main`'s node rather than the pinned one. Fetching by the pinned tag
  keeps the docs with the code and the site with the release.
- **The site in hugr-node, beside its extension repository on Pages.** The node is one part of the platform: install,
  the console, connecting and ETL are the platform's, and its chart pins the node, not the other way round.
- **Into duckdb-acl's site.** duckdb-acl is the open node, MIT, usable without the platform. Its site stays about that.
  The platform's site links it.
- **Versions committed to the repository** (`docusaurus docs:version` run by hand at each release): a copy of every
  release's docs in `main`, which a fix to an old version edits in place. A tag is already that copy.
- **The node's pages versioned by hugr-node's own releases**: a reader installs a platform release, not a node
  release, so the platform's tag decides which node's pages they read.

## Follow-ups

- The hugr-lab.com copy, if wanted.
- The console's "connect from DBeaver" card (its own spec), linking `connect/dbeaver`.
- An OpenLineage receiver in the demo, so the lineage section shows a run's DAG rather than only telling how to set it
  up (duckdb-acl RELEASE-PLAN, with 5.1b).
- The `trace` records read across nodes in the console (duckdb-acl spec 222's follow-up).
