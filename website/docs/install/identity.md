# Identity

How to set up the organisation's IdP for the platform: the nodes' workload identities, the console's and the tools'
clients, token exchange for the doors' secret and for sessions, and the claims people's roles come from. The platform is
run with Keycloak (the demo on kind and minikube) and Microsoft Entra ID (the demo's AKS run).

## What the platform asks of the IdP

| What | Used by | Named in the values |
| --- | --- | --- |
| The issuer | everyone | `platform.spec.idp.issuer` (umbrella: `global.idp.issuer`) |
| A client per node group, federated from the group's ServiceAccount | the group's nodes, to log in to tresor | `groups[].spec.identity.clientID` |
| The nodes' audience | people's tokens for the nodes | `platform.spec.console.audiences.nodes` |
| tresor's audience | the nodes' and the console's tokens for tresor | tresor-server's issuer `audience`, `platform.spec.console.audiences.tresor` |
| The console's public client | people signing in to the console | `platform.spec.console.clientID` |
| A tool's client | DBeaver, the JDBC driver | `platform.spec.firstPolicy.clients` |
| tresor's exchange client | tresor minting the doors' token | tresor-server's issuer `exchange`, `firstPolicy.clients` |
| The nodes' principal | tresor's grants to the nodes | `hugrInit.tresor.grants`, `hugrInit.tresor.nodesPrincipal` (umbrella: `global.idp.nodesPrincipal`) |
| The roles claim | the policy's role mappings | `platform.spec.firstPolicy.issuer.rolesClaim` |

## How a node logs in

A node holds no secret. The operator runs each group's pods as the ServiceAccount `hugr-node-<group>` and projects
its token with the IdP's federation audience (`platform.spec.idp.federationAudience`; by default
`api://AzureADTokenExchange`, Entra's). The node's tresor client sends that token to the IdP as a client assertion, as
its group's client (`identity.clientID`), and gets a token for tresor (with the scope `platform.spec.tresor.scope` when
the IdP needs one). tresor then reads the node's identity from that token. The node's side is
[the node's identity](../node/node.md#the-nodes-identity).

So the IdP trusts the cluster's ServiceAccount issuer, and each group's client is bound to its ServiceAccount's subject,
`system:serviceaccount:<namespace>:hugr-node-<group>`.

## Keycloak

What follows is the demo's realm (`test/demo/lib/idp-keycloak.sh`), without its test principals. Keycloak's federated
client authentication with Kubernetes ServiceAccounts needs a recent Keycloak; tresor-server's
[token exchange page](https://hugr-lab.github.io/tresor-server/token-exchange/#keycloak-a-serviceaccount-token) names
the version.

### The cluster's issuer

1. Add an identity provider of type `kubernetes` whose issuer is the cluster's ServiceAccount issuer
   (`kubectl get --raw /.well-known/openid-configuration`). The demo names it `k8s`; the clients below name it by that
   alias.
2. When Keycloak runs in the cluster and the issuer is private, Keycloak reads its discovery and keys with its own
   ServiceAccount token: bind that ServiceAccount to the ClusterRole `system:service-account-issuer-discovery`, and give
   Keycloak the cluster's CA (`--truststore-paths=/var/run/secrets/kubernetes.io/serviceaccount/ca.crt`).

### A client per node group

For each group, a client whose id is the group's ServiceAccount subject:

- client id `system:serviceaccount:<namespace>:hugr-node-<group>`: Keycloak's federated authentication takes only the
  assertion's `sub` there;
- confidential, service accounts enabled, standard flow off;
- client authenticator `federated-jwt` (Signed JWT - Federated), with the attributes `jwt.credential.issuer: k8s` (the
  identity provider's alias) and `jwt.credential.sub` (the subject above). No secret;
- `standard.token.exchange.enabled: "true"`: the node exchanges its sessions' tokens with this client
  ([Sessions](#sessions-the-nodes-act-for-people));
- mappers: an audience mapper for tresor's audience (`duckdb-secrets` in the demo), a group membership mapper (claim
  `groups`, not the full path), and a claim naming the client (`client_id` in the demo, which tresor reads as the
  service's identity). Write `multivalued: "true"` into the group membership mapper's config, in the realm's JSON or
  with `kcadm`: without it Keycloak (seen on 26.6.4) can issue simultaneous first tokens with `groups` as a string or
  absent, and the group's nodes stop with `the secret "hugr_policy_catalog" is not one the node may use`;
- its service-account user in the nodes' group (`hugr-nodes`: the nodes' principal `group:hugr-nodes`) and holding
  the nodes' realm role (`hugr_node`: the role tresor's actor rule names).

Then:

- the group's `identity.clientID` is that client id;
- `platform.spec.idp.federationAudience` is the realm's issuer: Keycloak's federated client authentication takes it as
  the assertion's audience.

A group added later needs its client here, and its client in the people's tokens' audience
([Sessions](#sessions-the-nodes-act-for-people)).

### The nodes' audience

People's tokens for the nodes carry an audience, `hugr` in the demo. Make it a client of the realm (confidential, no
flow enabled): an exchange's audience is a client id, and Keycloak refuses a custom audience string. acl checks this
audience on every token; the platform names it as `console.audiences.nodes`.

### The console's client

A public client for the browser:

- standard flow, PKCE with `S256`, direct access grants off;
- valid redirect URIs: the console's `https://<console-host>/callback` (the demo allows `https://<console-host>/*`),
  web origins the console's origin, post-logout redirect URIs the console's `https://<console-host>/`;
- audience mappers for the nodes' audience and for tresor's: Keycloak puts both in one token, which the console uses
  for its API and for tresor's console;
- an audience mapper for every group's client ([Sessions](#sessions-the-nodes-act-for-people)).

The console asks for the scopes `openid`, `profile` and `offline_access` (plus `platform.spec.console.scopes`). Keycloak
refuses `offline_access` to a user without that role, and the browser then says only "failed to fetch": the people
who use the console hold the `offline_access` role.

### A tool's client

DBeaver and the JDBC driver sign a person in with an application of their own. The demo's is a public client,
`hugr-desktop`:

- standard flow with PKCE `S256` and the redirect URI `http://127.0.0.1/*` (the browser on a loopback port);
- direct access grants on (a password sign-in, which the node runs);
- the device authorization grant on;
- audience mappers for the nodes' audience and every group's client.

Its tokens count once the policy has a client for it: list it in `platform.spec.firstPolicy.clients` with the flows
people sign in with (`{name: desktop, clientID: hugr-desktop, flows: [authcode, device]}`; add `password` only if the
IdP allows the password grant), or add it later with `CREATE CLIENT … CLIENT ID … FLOWS …`. With flows the doors
advertise it, and the tools need nothing but the front's host and port. The tools' side:
[DBeaver](../connect/dbeaver.md), [JDBC](../connect/jdbc.md).

### tresor's exchange client

tresor-server mints the doors' token ([The doors' secret](./charts.md#the-doors-secret)) by an exchange client at the
IdP. On Keycloak:

- **its client id is tresor's audience** (`duckdb-secrets` in the demo): Keycloak exchanges only when the requesting
  client is in the caller's token's audience;
- **standard token exchange enabled**, and the nodes' audience available to it: an audience mapper naming the client
  `hugr` (`included.client.audience`);
- **no secret**: client authenticator `federated-jwt`, `jwt.credential.sub` tresor-server's ServiceAccount
  (`system:serviceaccount:<tresor's namespace>:tresor`). tresor-server sends its projected ServiceAccount token, whose
  audience is the realm's issuer.

On tresor-server's side, from the demo's values (`test/demo/lib/services.sh`):

```yaml
exchangeToken: {enabled: true, audience: https://<keycloak-host>/realms/<realm>}
env:
  # the exchange posts to the IdP's token endpoint: a private CA beside the system roots
  - {name: SSL_CERT_DIR, value: /var/run/tresor/cas}
config:
  issuers:
    - issuer: https://<keycloak-host>/realms/<realm>
      # ... audience, claims, service
      exchange:
        client_id: duckdb-secrets
        client_auth: file
        assertion_file: /var/run/tresor/idp-token/token
        omit_client_id: true
```

tresor trusts a private IdP's CA for the token endpoint by `SSL_CERT_DIR`: the issuer's `ca_file` covers discovery and
keys only.

A minted token's `azp` is the exchange client's, so the policy needs a client for it:
`platform.spec.firstPolicy.clients: [{name: tresor, clientID: duckdb-secrets}]`.

### The values for Keycloak

Trimmed from the demo's values (`chart_values` in `test/demo/lib/platform.sh`):

```yaml
global:
  idp:
    issuer: https://<keycloak-host>/realms/<realm>
    nodesPrincipal: group:hugr-nodes
hugr-platform:
  platform:
    spec:
      idp: {federationAudience: https://<keycloak-host>/realms/<realm>}
      console:
        clientID: hugr-console
        audiences: {nodes: hugr, tresor: duckdb-secrets}
      firstPolicy:
        issuer: {name: idp, rolesClaim: realm_access.roles}
        administrators: platform_admin
        clients: [{name: tresor, clientID: duckdb-secrets}]
  hugrInit:
    tresor:
      grants: [group:hugr-nodes]
    door:
      audience: hugr
  groups:
    - name: a
      spec: {replicas: 2, size: small, identity: {clientID: "system:serviceaccount:hugr:hugr-node-a"}}
```

A Keycloak with a private CA gives it as `global.idp.caCert` (PEM, `--set-file`). tresor-server's issuer for the realm,
in the demo: `roles_claim: realm_access.roles`, `groups_claim: groups`, `service: {claim: client_id, client_claim: client_id}`.

## Microsoft Entra ID

What follows is the demo's AKS run (`test/demo/lib/idp-entra.sh`) and the charts' example values. The issuer is
Entra's v2, `https://login.microsoftonline.com/<tenant>/v2.0`.

### The app registrations

- **tresor's API and the nodes' API**, an app registration each, with:
  - v2 tokens (`requestedAccessTokenVersion: 2`) and the identifier URI `api://<app id>`;
  - app roles: tresor's holds the nodes' role (`hugr_node`); the nodes' holds the people's roles, the administrators'
    among them;
  - assignment required, so only a principal assigned one of the app's roles gets a token for it.
- A v2 token's `aud` is the API's client id (a GUID), and a token for it is asked with the scope
  `api://<app id>/.default`.

### A managed identity per node group

For each group:

1. A user-assigned managed identity.
2. A federated credential on it: the issuer is the cluster's OIDC issuer (AKS: `--enable-oidc-issuer`), the subject
   `system:serviceaccount:<namespace>:hugr-node-<group>`, the audience `api://AzureADTokenExchange`.
3. tresor's app role `hugr_node` assigned to it: the nodes' principal `role:hugr_node`.
4. The group's `identity.clientID` is the identity's client id.

`platform.spec.idp.federationAudience` keeps its default, `api://AzureADTokenExchange`.

### tresor-server's issuer and the nodes' scope

- tresor-server's issuer entry: `audience` tresor's API's client id, `roles_claim: roles`, no groups claim,
  `service: {claim: idtyp, equals: app, client_claim: azp}`. `azp` alone is wrong: a person's token carries it too, and
  tresor then takes people for services and refuses their grants.
- `idtyp` is an optional claim, set on **both** APIs' registrations (Token configuration, access token). tresor reads
  the tokens of both: without it an application's token for the nodes would pass for a person's.
- A node asks for tresor's token with a scope: `api://<tresor's app id>/.default`, as `global.idp.tresorScope` (or
  `platform.spec.tresor.scope`).

### The console

The console's application is a public client in the browser, with the redirect URI `https://<console-host>/callback`.
An audience written `api://…` is an Entra resource: the console asks a token for each by its refresh token, with the
scope `<audience>/.default`. So the console's audiences are the APIs' identifier URIs:

```yaml
platform:
  spec:
    console:
      clientID: <the console's application id>
      audiences: {nodes: "api://<nodes' app id>", tresor: "api://<tresor's app id>"}
```

The people's tokens for the nodes then carry the nodes' API's client id as their `aud`. The demo's AKS run lists it in
`firstPolicy.issuer.audiences`.

### The doors' secret: On-Behalf-Of

On Entra the exchange is On-Behalf-Of, as tresor's own application
(tresor-server's [Entra: On-Behalf-Of](https://hugr-lab.github.io/tresor-server/token-exchange/#entra-on-behalf-of-a-federated-credential)).
Without it `hugr_door` is written and granted, and nobody can read it: tresor answers `422`, no exchange client.

1. **tresor's API**: the delegated permission for the nodes' API, with admin consent, and a federated credential for
   tresor-server's ServiceAccount (the issuer is the cluster's OIDC issuer, the subject
   `system:serviceaccount:<namespace>:<tresor-server's ServiceAccount>`, the audience `api://AzureADTokenExchange`).
2. **tresor-server**: its projected token and its issuer's `exchange`:

   ```yaml
   exchangeToken: {enabled: true, audience: "api://AzureADTokenExchange"}
   config:
     issuers:
       - issuer: https://login.microsoftonline.com/<tenant>/v2.0
         # ... audience, claims, service
         exchange:
           client_id: <tresor's API's client id>
           client_auth: file
           assertion_file: /var/run/tresor/idp-token/token
           grant: on_behalf_of
   ```

3. **The platform**: `hugrInit.door.audience` is the nodes' API's client id, a GUID; the chart refuses an `api://` URI.
   `firstPolicy.clients: [{name: tresor, clientID: <tresor's API's client id>}]`, as on Keycloak.

An application has no user to exchange for: only a person's token for tresor reads `hugr_door`.

### A user's own access to Azure storage

A session reads a file in Azure storage as the person, not as the node: `read_parquet('abfss://…')` under a grant
`AS USER`. The storage decides by the person's own roles and ACLs, and no key is stored anywhere.

The node hands the session's token to tresor-server as it is. tresor-server exchanges it On-Behalf-Of, as the nodes'
API, for a token of the storage, and proves that application by its own ServiceAccount token.

What an administrator sets up once:

1. **The nodes' API**: the delegated permission *Azure Storage* `user_impersonation`, with admin consent; and a
   federated credential for tresor-server's ServiceAccount (the issuer is the cluster's OIDC issuer, the subject
   `system:serviceaccount:<namespace>:<tresor-server's ServiceAccount>`, the audience `api://AzureADTokenExchange`).
   A new credential takes some minutes to reach all of Entra: until then exchanges fail now and then with
   AADSTS700211.
2. **Both APIs**: the optional claim `idtyp`, as above.
3. **tresor-server**: `exchangeToken`, as for the doors' secret above, and in the issuer's entry, beside its `audience`
   and `exchange` (another client: `exchange` is not used for sessions, nor this one for the doors' secret):

   ```yaml
   sessions:
     audience: <the nodes' API's client id>
     exchange:
       client_id: <the nodes' API's client id>
       client_auth: file
       assertion_file: /var/run/tresor/idp-token/token
       grant: on_behalf_of
   ```

   `client_auth: azure` does not work with AKS workload identity: Entra takes no token that was itself got by a
   federated credential (AADSTS700231).

   An issuer's entry has one `sessions` audience. Of two platforms that share a tresor-server and an Entra tenant, only
   one can use this, unless they share the nodes' API.

4. **The platform**: `global.idp.sessionsAudience` (or `platform.spec.tresor.sessionAudience`), the same client id.
   Running nodes read it at their next start.
5. **The storage**: a data role (`Storage Blob Data Reader`) or directory ACLs for the people.
6. **The secret and the grants**, in SQL:

   ```sql
   CREATE PERSISTENT SECRET lake IN hugr_tresor (TYPE azure, PROVIDER access_token, ACCOUNT_NAME 'corplake',
     SCOPE 'abfss://data@corplake.dfs.core.windows.net/',
     ACCESS_TOKEN 'mint+exchange://https://storage.azure.com?scope=https://storage.azure.com/.default');
   CALL hugr_tresor.grant_secret('lake', 'role:analysts', ['use']);
   ACL ADMIN GRANT FUNCTION read_parquet TABLE TO ROLE analyst AS USER;
   ```

Grant the secret to roles or groups, not to a person: Entra gives a person a different `sub` in each application.

What does not work:

- a native user: Entra does not know it;
- an application's own session (an ETL job) by this exchange: Entra exchanges a person's token alone. The application
  reads the storage with a token of its own, see [below](#an-applications-own-access-to-azure-storage). A service's pool
  acting for a user works, by the user's token;
- a storage behind a policy that asks for more than the person's sign-in had, MFA for one: Entra refuses the exchange;
- one statement longer than the storage token's life, about an hour;
- a session whose client sends no renewed token, once the token it was opened with ends (an hour to an hour and a half):
  the rest of the session works, and a read with the user's own secret is refused, `this acl session's delegation grant
  has expired - connect again`. quack is always so: its protocol sends the token once. A Flight client that renews its
  token on the connection keeps the user's secrets.

**Turning it on and off.** Set the audience at the nodes after every tresor-server replica runs a version that knows
`sessions`. Before a rollback, take it away and revoke the nodes' grants: a person's own
`DELETE /v1/delegations` does not reach the grants made through a node, an administrator's does.

### An application's own access to Azure storage

An ETL job is an application, and reads the storage as itself: the storage's rights are granted to it, and no key and no
secret of it is stored. tresor-server (0.11.4 or later) gets its token: the application trusts tresor-server's
ServiceAccount.

1. **The application's registration**: a federated credential, with the issuer, subject and audience of the one above.
2. **The storage**: a data role or directory ACLs for the application's service principal.
3. **tresor-server**: the application as an identity it may make tokens for, with the one scope and the one destination
   ([the identities' reference](https://hugr-lab.github.io/tresor-server/configuration/)):

   ```yaml
   azure: {identity: workload, client_id: <tresor's API's client id>}
   dynamic:
     identities:
       - name: etl
         kind: azure
         client_id: <the ETL application's client id>
         scopes: [https://storage.azure.com/.default]
         destinations: [abfss://landing@corplake.dfs.core.windows.net/]
   ```

   Its pod needs `AZURE_TENANT_ID`, `AZURE_AUTHORITY_HOST` and `AZURE_FEDERATED_TOKEN_FILE`, the projected ServiceAccount
   token's path.
4. **The login**, written by tresor's administrator with `PUT /v1/secrets/etl_login`:

   ```json
   {"type": "tresor_service_login", "provider": "config",
    "scope": ["abfss://landing@corplake.dfs.core.windows.net/"],
    "params": {"flow": "rule", "identity": "etl", "scope": "https://storage.azure.com/.default"}}
   ```

5. **The secret and the grants**, to the ETL's role alone. Whoever may use this secret reads as the application:

   ```sql
   CREATE PERSISTENT SECRET etl_lake IN hugr_tresor (TYPE azure, PROVIDER access_token, ACCOUNT_NAME 'corplake',
     SCOPE 'abfss://landing@corplake.dfs.core.windows.net/', ACCESS_TOKEN 'mint+rule://etl_login#access_token');
   CALL hugr_tresor.grant_secret('etl_login', 'role:etl', ['use']);
   CALL hugr_tresor.grant_secret('etl_lake', 'role:etl', ['use']);
   ACL ADMIN GRANT FUNCTION read_parquet TABLE TO ROLE etl AS USER;
   ```

The job then reads `abfss://landing@…` through a node as in
[ETL: files read as the user](../etl/layouts.md#files-in-s3-read-as-the-user).

### The values for Entra

From `charts/hugr/ci/example-values.yaml`:

```yaml
global:
  idp:
    issuer: https://login.microsoftonline.com/00000000-0000-0000-0000-000000000000/v2.0
    tresorScope: api://tresor/.default
    tresorServiceClaim: idtyp
    tresorServiceEquals: app
    tresorServiceClientClaim: azp
    nodesPrincipal: role:hugr_node
hugr-platform:
  platform:
    spec:
      console:
        clientID: hugr-console
        audiences: {nodes: api://hugr, tresor: api://tresor}
      firstPolicy:
        issuer: {name: corp, rolesClaim: roles}
        administrators: hugr-admins
  hugrInit:
    tresor:
      grants: [role:hugr_node]
    door:
      audience: 00000000-0000-0000-0000-00000000a001 # Entra: the nodes' API's client id
  groups:
    - name: etl
      spec: {replicas: 2, size: large, identity: {clientID: 00000000-0000-0000-0000-000000000001}}
```

The names in it are placeholders: on Entra a client id is a GUID, and `console.clientID` is the console application's.

## Sessions: the nodes act for people

A node acts for its sessions at tresor. When a session opens, the node exchanges the session's token at the IdP, with
its group's client, for a token meant for tresor, and tresor grants it the delegation. With that grant a session reads
the user's own secrets: duckdb-acl's `acl_user_call`, and a function granted `AS USER`.

- **tresor-server 0.10.1 or later.** Under the grant a session uses only what its user may, never what the nodes may.
  So grant such a secret to the user or their roles, not to the nodes, and keep the person's roles in the exchanged
  token.
- **tresor's actor rule** names the role every group's identity carries
  ([tresor-server's configuration](./charts.md#tresor-servers-configuration)).

On Entra the node hands the session's token over as it is, and tresor-server exchanges it:
[A user's own access to Azure storage](#a-users-own-access-to-azure-storage).

On Keycloak (standard token exchange):

- each group's client has the switch on (`standard.token.exchange.enabled`);
- the people's tokens name every group's client in their audience: an audience mapper per group's client on the
  people's applications (the console's, the tools'), or one client scope holding them as a default scope there. A group
  added later is added there too. acl still checks its own audience; the added ones count only for the exchange.

Without them, every session's grant fails, tresor logs "the identity provider refused to exchange this acl session's
token", and a user's own secret is never read.

The node asks for a refresh token in the exchange, so that a grant can be renewed. Keycloak refuses one without the
client's `standard.token.exchange.enableRefreshRequestedTokenType`, and to a client-credentials principal even with
it. The node then takes an access token: such a grant lives as long as the session's token.

## The nodes' principal

The nodes' principal is the one principal every node's identity carries in tresor: `group:<name>` or `role:<name>`.
Keycloak's demo uses the group `group:hugr-nodes`; Entra's uses the app role `role:hugr_node`. Every group shares it.

It is named in three places:

- **`hugrInit.tresor.grants`**: the policy catalog's login is granted to it (the list may hold other principals);
- **tresor's actor rule**, by the nodes' role, so a node acts for its sessions;
- **native users**, below.

### Native users

A native user (duckdb-acl's `CREATE USER … PASSWORD …`, no IdP) is a secret of type `acl_user` in tresor. The node that
runs `CREATE USER` writes the user as itself, and every node reads it at a sign-in. That needs tresor-server 0.10.0 or
later and two settings:

- **The type's administrators, in tresor-server's configuration.** `policy.admins` lists the nodes' principal for that
  type alone. Such an administrator writes plain material and grants nothing:

  ```yaml
  policy:
    admins:
      - {principal: group:hugr-nodes, issuer: https://idp.example/realms/hugr, types: [acl_user]}
  ```

- **The use rule, in tresor's state.** `hugrInit.tresor.nodesPrincipal` (umbrella: `global.idp.nodesPrincipal`) makes
  hugr-init give that principal `use` of every `acl_user` secret, at every run.

Without the principal no rule is written, and `CREATE USER` is refused.

:::warning
The nodes' principal can read and replace every native user's password verifier. Give it to the nodes' accounts only.
A type is given whole: in a tresor-server shared by several platforms, give it to one platform's nodes, or to
platforms meant to share their users.
:::

## People's roles

- **The roles claim.** acl reads a person's roles from one claim: `realm_access.roles` on Keycloak (realm roles),
  `roles` on Entra (app roles). It is `platform.spec.firstPolicy.issuer.rolesClaim`.
- **The first policy maps one value.** The roles claim's `administrators` value becomes `platform_admin`, for each of
  the policy's clients ([The first policy](./charts.md#the-first-policy-and-the-first-administrator)). Every other role
  is the policy's, mapped in SQL ([duckdb-acl's authentication](https://hugr-lab.github.io/duckdb-acl/authentication/)).
- **A claim a grant's filter reads** (`acl_claim('region')`) is mapped on the policy's client too: the load test's
  client gives it `ATTRIBUTES (region = 'region')`, without which the claim is NULL.
- **Through tresor, a person stays a person.** A token tresor mints for the doors' secret is the person's own, with
  tresor's exchange client as its `azp`. It counts only through the policy's client for tresor, and an administrator
  reaches `platform_admin` only through that client's own mapping.
