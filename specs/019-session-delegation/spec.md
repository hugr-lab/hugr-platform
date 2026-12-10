# Spec 019: the nodes act for their sessions - Keycloak's token exchange for the nodes' clients

- **Status**: accepted (2026-12-10)
- **Date**: 2026-12-10

## Summary

A node acts for its acl sessions at tresor (hugr-node's tresor catalog attached with `ACT_FOR_SESSIONS`, tresor's
actor): when a session opens, the node exchanges the session's token at the IdP, with its own client there, for a token
meant for tresor. It then asks tresor for a delegation grant. With the grant, the session's calls read the user's own
secrets: duckdb-acl spec 207's `acl_user_call`, and a function granted `AS USER`.

Keycloak's standard token exchange takes such a request only when:
- the requesting client has its switch on;
- that client is in the subject token's audience.

The demo's realm had neither, so every session's grant failed. This spec sets both in the demo's realm, documents them
for an installation's Keycloak, and adds a demo check that a session gets its grant.

## Problem

Found 2026-12-10 on the minikube demo, with the OTel collector of spec 018: tresor logged 896
`session_grant error: the identity provider refused to exchange this acl session's token`. No `POST /v1/delegations`
reached tresor in the whole run. Keycloak's events named the causes, one after the other:
1. `Standard token exchange is not enabled for the requested client` (client `system:serviceaccount:hugr:hugr-node-a`);
2. with the switch on: `client is not within the token audience`. A person's token names `hugr` (the nodes' audience,
   which acl checks), never a node's client.

Both were tried on the live realm through Keycloak's admin API. After both, tresor logs
`delegation granted actor=client:system:serviceaccount:hugr:hugr-node-a`, and `POST /v1/delegations` answers 201.

No check of the demo covered it: nothing a check reads needed a grant.

## Design

- **The demo's realm** (`test/demo/lib/idp-keycloak.sh`):
  - **The switch.** Every node client, platform A's and B's, gets `standard.token.exchange.enabled: "true"`.
  - **Platform A's people.** Their clients get an audience mapper per node client of platform A
    (`included.client.audience`, access token only):
    - `demo-analyst-a`, `demo-analyst-b`, `demo-breakglass`;
    - the console's `hugr-console`.
  - **The administrator.** `demo-admin` sessions run on both platforms, so it gets the node clients of A and B.
  - **The seeder** gets none: it opens no session at a node.
  - **The audience acl checks** stays `hugr` (or `hugr-b`). The added values are what Keycloak checks for the exchange.
    They give nothing at acl, whose clients name their audiences.
- **No refresh token in the exchange.**
  - The node first asks for one, so that a grant can be renewed (tresor's actor, ext-common's `with_refresh`).
  - Keycloak refuses it without the client's `standard.token.exchange.enableRefreshRequestedTokenType`. Set to
    `SAME_SESSION`, it still refuses a client-credentials principal ("creating a new session is needed"), which is what
    the demo's principals are.
  - Either way the node falls back to an access token, so a grant lives as long as the session's token.
  - Renewal for people signed in by the browser (the console) is a follow-up.
- **The README (an installation's Keycloak).**
  - Each group's client needs the standard token exchange switch.
  - The people's applications need every group's client in their tokens' audience: an audience mapper per group
    client, or one client scope holding them as a default scope of those applications.
  - A group added later needs its client added there too.
  - Entra's way is On-Behalf-Of and is not covered here.
- **The demo check** (`check_session_delegation`, step 4b2 after the front's, Keycloak only as the federation checks
  are):
  - analyst_a's own session on a node of group a, held open after its statement (the checker's `-hold`). tresor's
    actor drops a session that closes before its exchange runs, so a session of one statement may never be exchanged.
    Main's first demo run after the merge failed that way: its `SELECT 1` through the front closed first;
  - within 60 s, tresor's logs (both replicas, since the statement) show `delegation granted` with the actor
    `client:system:serviceaccount:hugr:hugr-node-a`.

## Security

- **Who may exchange.** A node client named in a person's token may exchange that token, and only for what its own
  scopes give: its audience mapper names tresor's audience, `duckdb-secrets`. Keycloak caps the exchanged token's
  expiry at the person's token's. tresor then decides whether a node acts for anyone at all, by its actor rule on the
  nodes' role (`role:hugr_node`).
- **What the grant passes on.** tresor-server 0.10.1 or later (its spec 043, tresor specs/059): under the grant a
  session uses only what its user may - the user's grants and the use-by-type rules naming the user's principals, by
  the roles of the exchanged token. 0.10.0 also passed on what was granted to the nodes, so a session used what its
  node may. The umbrella pins 0.10.1 (2026-12-10). A secret read for a user is granted to that user or their roles,
  never to the nodes, and the exchanged token must keep the person's roles: the demo's realm does (scenario (c) on
  minikube, 2026-12-10: analyst_a reads with its own secret, analyst_b gets tresor's refusal, never the node's).
- **acl is unchanged.** acl's clients still check the audience they name, `hugr`. A token naming a node's client
  gains nothing at acl.
- **No secret is involved.** The node clients authenticate by their ServiceAccount tokens, as before.

## Testing

- The demo: `check_session_delegation` on kind (CI) and minikube.
- It fails without the realm's change, as the 2026-12-10 run showed: no grant, only the refusal.

## Alternatives considered

- **The people's tokens name one shared client for all nodes.** A node authenticates as its group's client, so the
  requester is always a group's client. One shared client would need a credential the nodes share.
- **Keycloak's legacy token exchange.** Deprecated, and it needs fine-grained admin permissions v1.

## Follow-ups

- The demo's check of a user's own secret (`acl_user_call` and `AS USER` through the front). It waits for duckdb-acl's
  `acl_user_call: the session is gone`, seen on the same run once the grant was there.
- Renewing a grant for browser sessions (refresh tokens in the exchange).
