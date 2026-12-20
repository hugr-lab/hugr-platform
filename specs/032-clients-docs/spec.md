# Spec 032: the clients' pages in the platform's site

- **Status**: draft
- **Date**: 2026-12-20

## Summary

The owner, 2026-12-20: "one documentation for all the clients, embedded in the platform's documentation". The
clients - the JDBC driver and the DBeaver plugin, the ADBC driver (acl-clients spec 019), the service pools in Go,
Python and Java (acl-clients spec 018), and how each signs in - get their pages in acl-clients `docs/`, and the
platform's site carries them as a section, the way it carries hugr-node's (spec 029): fetched at the acl-clients
release the platform pins, versioned with the platform's releases.

## Problem

- The clients are documented in four places: acl-clients' READMEs, duckdb-acl's site (`clients/adbc`, `dbeaver`,
  `quack`, `powerbi-fabric`), this site's `connect/` pages, and the specs. A service author looking for the pool, or a
  person for the ADBC driver, has no one place.
- The pool and the ADBC driver bring the parts a platform user needs most - signing in (the IdP found by the node, a
  native user, the workload's identity) and a service next to the platform (spec 031) - and they belong to a client
  release, not to a platform release.

## Design

- **acl-clients `docs/`**: plain Markdown pages with no front matter (as hugr-node's `docs/`), written with the code
  and released with its tags:
  - `clients.md` - which client for what (a person's tool, a program, a service acting for users);
  - `sign-in.md` - the flows, the IdP the node offers, a native user, the workload's identity (a Kubernetes
    ServiceAccount, GCP, Azure, AWS), every credential a source;
  - `jdbc.md`, `dbeaver.md`, `adbc.md` (the driver: Python, R, C, Go, .NET), `pools.md` (Go, Python, Java: acquire,
    act as, the refusals, the user's token as is or exchanged);
  - a page added later comes after them.
- **The pin**: `website/acl-clients.version` holds the acl-clients tag the platform documents (a tag, never a branch -
  the site describes what a release published). A platform release changes it as a chart change changes the node's.
- **The fetch**: `scripts/docs/clients_docs.sh <docs folder> [<git ref>]`, the twin of `node_docs.sh`: reads the pin
  (the working tree's, or the ref's when `pages.yml` snapshots a version), clones acl-clients at that tag, writes the
  pages into `<docs folder>/clients/` with front matter (their position; `custom_edit_url` to the file at the tag) and
  `VERSION`; `sidebars.ts` names the section by it ("Clients (acl-clients vX.Y.Z)"). `docs-build.yml` and `pages.yml`
  run it beside `node_docs.sh`.
- **This site's `connect/` pages keep the platform's part** - the front's address, its CA, the console's Connect page,
  what is sticky through the front - and link to the clients' pages for the rest; what is generic about a client moves
  to acl-clients. A new page `connect/services.md` is spec 031's recipe: the ServiceAccount, the projected token,
  the first policy's `services`, the pool's configuration.
- **duckdb-acl's client pages** stay its own (a node without the platform: the door, its stock clients) and link to
  the clients' section for our drivers and pools.
- **acl-clients' READMEs** shrink to building and testing, and point at the section.

## Security

Documentation only. The pages show credentials as sources (a file, a metadata endpoint), never a value in an example;
the fetch clones a public repository at a tag and runs nothing from it.

## Testing

- `docs-build.yml`: the site builds with the clients' section at the pinned tag (a broken link fails the build, as
  today); `clients_docs.sh` refuses a pin that is not a tag of acl-clients and a page that brings its own front matter.
- `pages.yml`: a version snapshot carries the clients' pages of the pin at that platform tag.

## Alternatives considered

- **The clients' pages written in this repository**: one place, but they would describe a client release from outside
  it and drift from the code; the node's pages taught the opposite (spec 029).
- **A docs site of acl-clients' own**: a fifth place; the owner asked for one documentation, inside the platform's.
- **The pin in the charts**: the charts deploy no client; a file beside the site is the honest place.
