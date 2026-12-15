# Spec 025: user context scripts and source cache resets in the console

- **Status**: accepted (2026-12-13)
- **Date**: 2026-12-13

## Summary

This is the platform's side of duckdb-acl specs 212 and 214, which hugr-node v0.6.0 carries.
- **User context scripts.** An administrator writes them in the console beside the session scripts, at the same three
  levels.
- **Source caches.** For each attached physical catalog, an administrator sees and edits its cache reset scripts. A
  change made outside acl (a migration, an ETL tool) is reset on every node with one action, which automation can also
  call through the console's API.

The owner, 2026-12-13: the hugr-node tag first, then the platform; the node and platform work of 214/212 is this
session's.

## Problem

- **acl 212** adds a user context script, run on every call in the user's context (`AS USER`, `acl_user_call`):
  - its budget (`operator_memory_limit`) and its variables;
  - written with `ALTER … SET USER CONTEXT SCRIPT`;
  - read from the `call_script` and `call_on_error` columns of `platform.roles`, `platform.resource_groups` and
    `platform.role_resource_groups`.

  The console edits only session scripts (spec 016).
- **acl 214** resets a source's metadata cache on the other nodes after a principal's DDL, by per-catalog scripts with
  defaults per extension. It also offers `platform.refresh_source(database[, schema[, table]])` for a change made
  outside acl. The console shows neither, and nothing on the platform calls the refresh.

## Design

### User context scripts (beside spec 016's editor)

- **Where.** The session script dialog (a group's, a role's, a grant's) gets a second tab, **User context**. It has
  the same form, SQL and on-error, with acl's values `fail call` and `continue`.
- **The API.** Spec 016's routes take `kind: "session" | "call"` (default `session`):
  - `GET policy/session-script?…&kind=` reads `call_script` and `call_on_error`, with their version;
  - `preview` composes `ALTER … SET USER CONTEXT SCRIPT '<sql>' ON ERROR FAIL CALL | CONTINUE`, or `DROP USER CONTEXT
    SCRIPT`;
  - the write runs only the statement shown, while the script is as it was read (spec 013's way).
- **No trial.** acl's `platform.try_session_script` has no `call` kind, and a call's script runs inside a call scope
  that a trial does not open. The tab says so; trying one is a later acl spec if it is wanted.
- **The text's guidance** (acl's docs): keep to `SET` and `SET VARIABLE`, because the script runs on every call. The
  dialog shows that line; the server does not parse the script, and the node decides.

### Source cache resets (the Policy page's sources)

- **What is shown.** For each attached physical catalog in `policy/sources`, its three levels (`TABLE`, `SCHEMA`,
  `SOURCE`), each with:
  - its script, or the extension's default and that it is the default;
  - `''` shown as "nothing at this level".

  This needs a view in acl, which does not exist: `platform.source_cache_resets` with database, level, sql and origin
  (`default` or `set`). It is asked of duckdb-acl as an acl spec; it is the one dependency of this spec.
- **Editing** (the `policy` bundle). A dialog per catalog edits a level's script:
  - set composes `SELECT platform.set_source_cache_reset('<db>', '<level>', '<sql>')`;
  - back to the default composes `SELECT platform.drop_source_cache_reset('<db>', '<level>')`;
  - like every policy editor, it previews the statement and writes only what was shown;
  - the variables `${database}`, `${schema}` and `${table}` are explained in the dialog.
- **Refresh on every node** (the `cluster` bundle, the console's `infrastructure` right):
  - **Where.** A catalog's action, with an optional schema and table.
  - **What runs.** `SELECT platform.refresh_source('<db>'[, '<schema>'[, '<table>']])` on one node as the person.
    acl writes the change to the policy's log, and every node resets that catalog (spec 213's notices, spec 023's
    relay).
  - **The route.** `POST policy/sources/{database}/refresh` with `{schema?, table?}`.
  - **The audit.** The orchestrator records `source.refresh` with the person and the catalog, never a script (spec
    022).

### The orchestrator and automation

- **The orchestrator calls nothing by itself.** It cannot tell that a source's schema changed outside acl: a
  migration, dbt run on another path, or an `ACL NATIVE` DDL.
- **A pipeline that makes such a change** calls the refresh route with its own token from the IdP. This is the same
  route and right as a person's: a service principal that holds the `infrastructure` right in the console's mapping.
  The docs show it as a pipeline's last step.

## Security

- **User context scripts** are the `policy` bundle's alone, as session scripts are. A script runs as the node with the
  user's credentials (acl's warning), and the dialog repeats that warning.
- **Cache reset scripts** run as the node, so they are the `policy` bundle's as well. A refresh is the `cluster`
  bundle's: it changes no policy, only what every node re-reads.
- **No script text** in a log or an audit record. A refresh's record names the catalog, schema and table, which are
  physical names. Like spec 022's other records, it goes only to the platform's destination.

## Testing

- **Unit, the console's API:**
  - kind `call`: the read, the composed `SET` and `DROP USER CONTEXT SCRIPT` with `ON ERROR` written in acl's form, a
    stale version refused, statements not shown refused;
  - cache resets: the composed set and drop for each level, `''`, a stale read refused;
  - the refresh's statement with and without schema and table, and the `infrastructure` right required.
- **Web:** the User context tab; a catalog's levels with defaults; the refresh action.
- **The demo:**
  - a user context script on group a, with `SET VARIABLE` read by a function granted `AS USER`;
  - a source's `TABLE` script set and dropped back to its default;
  - a table made in `sales` behind acl, then the refresh from the console: a node of the other group lists it.

## As built (part 1, 2026-12-13)

- **Part 2 waits for duckdb-acl spec 215.** Showing and editing the cache reset scripts needs its view
  `platform.source_cache_resets` (database, type, attached, level, sql, origin). It is read from a node of the group
  whose catalogs are shown, because attached catalogs are node-local. Nothing of part 2 is in the console yet.
- **The editor's kind.** `kind` rides in the form and in `GET policy/session-script?…&kind=call`; none is a session
  script.
  - A user context script's version names its kind, so a session script's version, sent for the same owner's user
    context script, is stale (409). Without that, two scripts with the same text and policy would share a version.
  - A trial of kind `call` is refused (422) before the node is asked.
- **A revoke's warning.** The resource group editor's "taking a role out drops its grant's scripts" now counts a
  grant's user context script too (`call_script IS NOT NULL`).
- **The refresh** runs on a node that writes (`s.write`), as a policy write does: acl writes the change to the
  policy's log. acl answers `true`; the console answers the node and the names.
  - `source.refresh` is recorded done, refused (the node judged it) or failed (no node wrote it).
  - The Sources part is offered to the cluster bundle even without the exposures read. Its source list is the
    exposures reader's, so such a person types the source's name.
- **The demo** has no function granted `AS USER`, so no call runs the user context script there; acl's suite does.
  - The check writes group a's script from the console, reads it back with its policy, sees the session script
    untouched, drops it, and has a trial refused.
  - The refresh check does not list a table made behind acl. The demo's PostgreSQL source runs the staleness check
    (spec 024), so the table would be listed without any refresh. The proof is the nodes' own count of the reset,
    `acl.source.cache_resets{database="sales"}`, from at least two nodes (both groups), and the orchestrator's
    `source.refresh` record with the person.

## As built (part 2, 2026-12-13)

- **The view.** `platform.source_cache_resets` (duckdb-acl spec 215, 3183f7e) is read on a node of the group the
  person picks (`GET policy/source-cache-resets?group=`; none: any node that seats the person). The answer names that
  node and its group, because attached catalogs are a node's own.
  - The read is offered to whoever the node lets read the view (console_info's `my_views`). A reader the node shows
    no script (sql NULL) sees "not shown" and no edit.
  - A catalog's version digests its three levels: each one's script as shown, whether it is shown, and its origin.
- **The edit** (the policy bundle):
  - `POST policy/source-cache-reset/preview` composes `CALL platform.set_source_cache_reset('<db>', '<LEVEL>',
    '<sql>')`, or `CALL platform.drop_source_cache_reset('<db>', '<LEVEL>')` for "back to the default";
  - every value is a literal, and the level is one of TABLE, SCHEMA, SOURCE;
  - an empty script is written as `''`, nothing at that level; a blank one is refused;
  - the write runs only the statement shown, while the catalog is as read: 409 `resets_changed` otherwise, 409
    `not_shown` for another statement;
  - a default that is already the level's, a script as stored, and a level whose script the node does not show are
    refused before any node writes.
- **No orchestrator record.** As for the other policy editors, acl's own `written` event records the write. A refused
  write is logged with the catalog and the level, never the script.
- **The web.** The Sources page has a "Cache reset scripts" section: a group picker (the fleet's groups), each
  catalog's levels with a set/default badge, and an edit dialog that previews the statement. The Sources part is
  also offered to a reader of the view.
- **Remaining:** the demo check `check_source_cache_resets` (test/demo/lib/callscripts.sh) is written but not in
  run_checks. The demo's node (hugr-node v0.6.0) lacks spec 215; it is wired at the hugr-node re-pin that carries it,
  and then this spec is implemented.

## Alternatives considered

- **Detecting schema changes in the orchestrator** (polling the sources): it would need the sources' credentials in
  the orchestrator, which holds none, and a poll per source.
- **A trial for user context scripts now:** acl has no call kind for it; the editor ships without it.
- **Parsing scripts in the console** to enforce `SET`-only: the node is the judge of SQL (duckdb-acl's grammar rule);
  the console only advises.
