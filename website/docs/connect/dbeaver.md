# DBeaver

DBeaver connects to the platform with the **Hugr Platform for DBeaver** plugin, through the front's Flight SQL door.
This page covers what is the platform's: the front's address, the client people sign in with, and the group. The
plugin's general setup and everything it shows are on duckdb-acl's
[DBeaver page](https://hugr-lab.github.io/duckdb-acl/clients/dbeaver/).

The console's **Connect** page says the same for your platform: the update site, the front's host and port, the
platform's CA when the front's certificate is its own, and the clients the door signs you in with (see
[the console](../console.md#connect)). It shows the address once the installer gives it (`front.address`, see
[the charts](../install/charts.md)).

## Install the plugin

From the update site, once:

1. In DBeaver, **Help → Install New Software…**. In **Work with**, enter
   `https://hugr-lab.github.io/acl-clients/dbeaver/`, select **Hugr Platform for DBeaver**, click Next and accept the
   license (MIT).
2. DBeaver asks whether to trust the PGP key the plugin is signed with. Its fingerprint is
   `AE3D 7257 F4FA 2848 A5EF  A042 56AC 9F6F 979E 19EC` (hugr-lab releases). Trust it and restart DBeaver.

The plugin needs DBeaver CE 26.2 or later. DBeaver finds its updates at the same address (**Help → Check for
Updates**).

Without the update site (no internet access, a proxy that blocks github.io, or a release candidate):

1. Download `acl-dbeaver-<version>.zip` and `acl-dbeaver-<version>.zip.sha256` from the
   [acl-clients releases](https://github.com/hugr-lab/acl-clients/releases). Check the zip with
   `shasum -a 256 -c acl-dbeaver-<version>.zip.sha256` (on Linux, `sha256sum -c`).
2. **Help → Install New Software… → Add… → Archive…**, pick the zip, then go on as above.

A plugin installed from a zip is updated from the next release's zip.

## Connect to the front

1. **New Database Connection → Hugr Platform**.
2. **Host**: `<front-host>`, the front's public address (see [The front](./front.md#the-address)).
3. **Port**: 32010, the template's default and the front's Flight SQL port. Use another only if the platform sets
   `spec.front.flightPort`.
4. **Sign-in**: leave user and password empty. **Connect** opens the identity provider's page in your browser. Fill
   in user and password only for the password sign-in (see [The client you sign in with](#the-client-you-sign-in-with)).
5. **TLS**: if the front's certificate comes from the platform's internal CA, put that CA in the system trust store or
   name its PEM file in the driver property `tlsRootCerts`. **Trust the node's certificate without checking it** is for
   a self-signed development node only.

There is no group to pick. The front seats the connection on a node of your resource group, and every call of the
connection stays on that node (see [Which node a connection lands on](./front.md#which-node-a-connection-lands-on)).

## The client you sign in with

The plugin asks the door which issuer and client to sign in with, so the connection needs only host and port. The door
advertises a policy client that has a `CLIENT ID` and `FLOWS`. The console's client accepts tokens only. A client of
`firstPolicy.clients` with `flows` is written with its id and flows by the node that writes the first policy (hugr-node
v0.6.5 or later), so a platform installed with one advertises it from the start:

```yaml
platform:
  spec:
    firstPolicy:
      clients: [{name: desktop, clientID: <desktop-client-id>, flows: [authcode, device]}]
```

A catalog that already has its policy gets the client from SQL (below): the first policy is written once.

At the IdP, that client is a public client that allows:

- the authorization code flow with PKCE (S256) and a redirect URI `http://127.0.0.1/*` (the driver listens on a free
  loopback port);
- the device authorization grant, for device codes;
- direct access grants, for the password sign-in only.

Its tokens carry the nodes' audience. See [Identity](../install/identity.md) for Keycloak and Entra.

In a policy that has no such client, an administrator writes it, for example on the console's
[SQL page](../console.md#the-sql-page) as a holder of the `policy` bundle:

```sql
CREATE CLIENT desktop ISSUER <issuer> AUDIENCES ('<nodes-audience>') AZP ('<desktop-client-id>')
    ROLES FROM ('<roles-claim>') CLIENT ID '<desktop-client-id>' FLOWS (authcode, device);
```

- `<issuer>` is the policy's issuer name (`firstPolicy.issuer.name`), `<roles-claim>` the claim the people's roles
  come from.
- How a token's role values become roles (`UNMAPPED`, mappings) is the client's own: see duckdb-acl's
  [issuers and clients](https://hugr-lab.github.io/duckdb-acl/authentication/#issuers-and-clients).
- An administrator reaches `platform_admin` only through a mapping of this client. The first policy maps the
  administrators' claim value for its own clients; for a new client, map it too:

  ```sql
  MAP CLAIM '<administrators>' FROM CLIENT desktop TO ROLE platform_admin;
  ```

The demo writes such a client in `test/demo/lib/seed.sh`, with `FLOWS (password, authcode, device)`.

Where each sign-in runs:

- **Browser and device code** run between your machine and the IdP, so the IdP must be reachable from your machine.
- **User and password**: the node runs the IdP's password grant itself, inside the cluster, as the one client with
  `FLOWS (password)` (a node has at most one). A native user of the platform
  ([`CREATE USER`](https://hugr-lab.github.io/duckdb-acl/authentication/#native-users)) signs in this way too. DBeaver
  keeps a saved password in its own credentials store; prefer the browser sign-in.

## What you get

The tree is your virtual catalog, as the policy shows it to you. An administrator also gets the **Access control**
folder and the **Access control ▸** menu: a management console, a native console (`passthrough` only) and view-as. See
duckdb-acl's [DBeaver page](https://hugr-lab.github.io/duckdb-acl/clients/dbeaver/) and the plugin's
[README](https://github.com/hugr-lab/acl-clients/tree/main/dbeaver).

On the platform:

- The node's own items in the Access control folder (its sessions, load and doors) are those of the node the front
  seated the connection on. The console's [Fleet](../console.md#the-fleet-groups-scaling-and-the-plan) shows every
  node.
- An administrator is served by the nodes of their resource group, like anyone; a principal bound to no group goes to
  the policy's default group. The first policy binds `platform_admin` to the groups installed with it.

## When it fails

- `hugr: no node of group <g> can take a new session - retry`: your group has no node that takes a new session now.
  See [No node to take the connection](./front.md#no-node-to-take-the-connection).
- The sign-in finds no client: the door advertises none with the flow asked for. See
  [The client you sign in with](#the-client-you-sign-in-with).
- A refusal after sign-in comes from the node and says why (no client accepts the token, no role, another group
  that has no node). duckdb-acl's [Authentication](https://hugr-lab.github.io/duckdb-acl/authentication/) lists the
  verification refusals.
