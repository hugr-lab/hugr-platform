# Spec 030: "Connect from DBeaver" in the console

- **Status**: implemented (accepted and built 2026-12-17; the node part is hugr-node spec 063)
- **Date**: 2026-12-17

## Summary

A person who signs in to the console sees a card that says how to reach the platform from DBeaver. It holds the
plugin's update site, its release zip for an offline install, and the front's address to paste into **New Database
Connection → Hugr Platform**. It also offers the CA file, when the front's certificate is the platform's own. The
plugin needs nothing else: it asks the door which issuer and client to sign in with: the Flight handshake's `discover-auth`, the same document
the quack door serves at `/.well-known/quack-auth` (duckdb-acl specs 062, 064).

For that to work, the policy needs a client that DBeaver signs in with: `CLIENT ID` and `FLOWS` in a `CREATE CLIENT`.
The first policy writes it, from a client the administrator registers at the IdP and names in the platform's values.

The owner, 2026-12-17: the release order has "a 'connect from DBeaver' card in the console" after the platform's docs.
DBeaver declined our driver for its built-in list (dbeaver/dbeaver#43375), so the plugin is installed from our update
site.

## Problem

- **The plugin has no address to start from.** The front's public address is not known to the platform: the
  administrator gives it only inside `hugrInit.door.scopes` (`quack:<host>:<port>`), for the doors' secret. A person
  learns host and port from whoever installed the platform.
- **The door advertises no client.** The first policy writes every client token-only (`AZP (…)`, hugr-node
  `hugr_node_agent.cpp`), so the door's discovery document names no client to sign in with. The demo adds one by hand
  (`test/demo/lib/seed.sh`: `CLIENT ID … FLOWS (password, authcode, device)`). An installation without that step leaves
  DBeaver unable to sign in.
- **The plugin's address lives in docs only.** `https://hugr-lab.github.io/acl-clients/dbeaver/` and the release zip are
  on duckdb-acl's and the platform's docs pages, not where a person signs in.

## Design

### The front's public address

- **`spec.front.address`**: the host clients reach the front by, and optionally its ports when they differ from the
  Service's (an outside load balancer). The shape is `{host, flightPort, quackPort}`: the host is required, and the
  ports default to `flightPort` / `quackPort`.
- **Validation:**
  - the host is a DNS name or an IP literal;
  - no scheme, no path;
  - a loopback host is refused unless `hugrInit.door.allowLoopback` (the demo's stand).
- **The chart's value is `front.address`.** It is optional: without it the card shows no address and says the platform
  does not know its own.
- `hugrInit.door.scopes` stays as it is. Deriving it from `front.address` is a follow-up, not this spec.

### The client DBeaver signs in with

- **`spec.firstPolicy.clients[].flows`**: optional, a subset of `authcode`, `device`, `password`. A client with flows is
  written with `CLIENT ID '<clientID>' FLOWS (…)` beside its `AZP`, so the door advertises it.
  - The bootstrap document's first policy carries the flows (`nodeproto.FirstPolicyClient.Flows`; Validate refuses an
    unknown flow).
  - The node writes them (a hugr-node spec, with its e2e).
- **The IdP side** is an install step on `install/identity.md`: a public client with PKCE and a loopback redirect
  (`http://127.0.0.1/*`), device code if wanted. Its tokens carry the nodes' audience and the roles claim, like the
  console's.
- **A catalog that already has its policy** gets the client by `CREATE CLIENT … CLIENT ID … FLOWS …`, or an
  `ALTER CLIENT`, from the SQL page. The docs give the statement. The first policy is written once and is never
  re-applied.
- **The card names the client the door advertises.** The console's server reads a node's Flight door's discovery
  document - its `discover-auth` handshake (duckdb-acl spec 064), asked with no bearer, as the plugin asks it - from the
  first node of the platform that answers, and serves it at `GET /api/v1/console/connect` to anyone signed in. Every
  node has the Flight door; the quack door's `/.well-known/quack-auth`, the same document, is only on a group with
  `doors.quack` (the demo's check found a platform with none). It is composed live from the policy, so the card says
  only what the plugin will find.

### The card

- **Where**: a page of its own, **Connect**, in the console's menu for every signed-in person (no right needed: it holds
  nothing that is not public). It is also the landing page of a person whose rights open no other page: that person
  saw "Nothing here for you" before. The docs' `connect/dbeaver.md` links it.
- **What it shows**, each with a copy button:
  1. **The plugin**: the update site `https://hugr-lab.github.io/acl-clients/dbeaver/`, and a link to the latest
     release, whose `acl-dbeaver-*.zip` installs offline. It is a link, not a request: the console asks GitHub nothing.
  2. **The connection**: **New Database Connection → Hugr Platform**, host and Flight port from `spec.front.address`.
  3. **The CA**: when the front's certificate is issued by the platform's internal CA, a download of that CA (public:
     the `hugr-ca-bundle` ConfigMap's internal CA, never a key). When the administrator's own certificate is used, no
     download is shown.
  4. **Sign-in**: the client the door advertises (its name and flows), or a warning that the door advertises none, with
     a link to `install/identity.md`.
- **The console's config answer** (`/api/v1/console/config`) gains `front: {host, flightPort, quackPort}` when the
  address is set. The CA is a new route, `GET /api/v1/console/ca.pem`, open like the config.

## Security

- **Nothing on the card is a secret.**
  - The address and the CA are public by nature: a client needs them before any sign-in.
  - A client id and its flows are public: the door's discovery document already serves them to anyone.
- **The CA route serves only the internal CA's certificate**, read from the trust bundle's ConfigMap: never a key and
  never a Secret's data.
- **The new client is public.** PKCE and a loopback redirect, so there is no client secret. The `password` flow is
  offered only if the administrator lists it, and the IdP must allow it.
- **No outbound call for the card**: the plugin's release is a link, and the discovery document comes through the
  console's own origin.

## Testing

- **Go**:
  - the webhook refuses a malformed address (a scheme, a path, a loopback host without `allowLoopback`);
  - the build carries a client's flows into the first policy;
  - nodeproto refuses an unknown flow;
  - the config answer has `front`;
  - the CA route serves the internal CA and nothing else.
- **Console (vitest)**: the card with an address, without one, with the internal CA, with the administrator's
  certificate, with an advertised client and with none.
- **hugr-node**: the e2e's first policy with a client's flows, and the door's discovery naming it.
- **The demo** (`check_console`): the console's config has the front's address and `internalCA`; `ca.pem` is a
  certificate and no key; the door's discovery read through the console's origin names the realm's desktop client.
  The demo keeps writing that client in `seed.sh`: its client also takes the analysts' tokens (no `AZP`, `UNMAPPED AS
  ROLE`), and a first-policy client for the same tokens would be refused as a second client for them. The first
  policy's flows are proven by hugr-node's e2e (spec 063) and the build's golden document.
- **By hand**: DBeaver CE with the plugin from the update site connects to the demo by what the card says alone.

## Alternatives considered

- **Derive the address from `hugrInit.door.scopes`.** The scopes are quack's, and an installation may list several. An
  address of its own says what the card shows and is checked as one.
- **Reuse the console's client for DBeaver.** One registration fewer, but the console's client is a browser
  application with its own redirect URIs. Adding a loopback redirect and the device flow to it widens what that one
  client may do.
- **A downloadable DBeaver connection file** (`data-sources.json`). DBeaver imports it, but it describes a whole
  workspace's connections. Two fields to paste are less to get wrong.

## Follow-ups

- `hugrInit.door.scopes` derived from `front.address` and the console's address.
- The same card for the JDBC driver and the duckdb CLI (quack), once their pages are settled.
