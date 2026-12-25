# Policy as code: who keeps what

The platform's policy can live in files, reviewed and synced like code. This page is a recommended way to divide that work
between the platform's administrators, the people who own the data, and the people who answer for access. It is a way to
work, never a condition: a policy written by hand or in the console needs none of it. The statements are in duckdb-acl's
[Keeping a policy in files](https://hugr-lab.github.io/duckdb-acl/management-sql/#keeping-a-policy-in-files), and the cluster
profile's in [Node groups and the cluster profile](../node/cluster.md).

## Three responsibilities

| | Administrators | Domain owners | Access owners |
| --- | --- | --- | --- |
| Answer for | the platform | what the data is | who reads it |
| Keep in files | the cluster profile (sources, extensions, settings, node scripts); roles, resource groups, mappings, function grants, the catalogs and their owners, session scripts | tables, views, functions, references and comments of their catalog | grants on the catalog's schemas and objects: columns, masks, row filters |
| Policy sets | `platform`, `profile`, `scripts` | `<domain>_model` | `<domain>_access` |
| Do not touch | a domain's tables | grants, roles | roles, tables |

- **The list of roles is the administrators'.** A domain asks for a role, by a pull request to the administrators' files or a
  ticket. They define it, bind it to a resource group and map the identity provider's groups to it. The domain then grants
  to it.
- **A person gets roles from the identity provider**: a group there, a `MAP` here. One person may have several roles.
- **Domain and access owners may be the same people.** Then one set holds both: `CONTAINS (objects, grants)`. It is also
  simpler: a table and the grants on it come and go in one sync.

## The repository

```
hugr-policy.yml               which folder is of which policy set
cluster/                      administrators: the cluster profile
  profile.sql
platform/                     administrators
  groups.sql  roles.sql  domains.sql
scripts/                      administrators: session scripts
  analyst.sql
domains/sales/model/          the owners of the sales data
  orders.sql
domains/sales/access/         who answers for access to it
  analyst.sql
```

```yaml
# hugr-policy.yml
repository: corp/policy
sets:
  profile: cluster/**
  platform: platform/**
  scripts: scripts/**
  sales_model: domains/sales/model/**
  sales_access: domains/sales/access/**
```

It may be one repository, with a required reviewer for each folder, or one for the platform and one for each domain. One
repository has an advantage: its sets are synced together, as one version of the policy.

## What administrators do

**Once.** The charts' values and the first policy make the platform: the IdP's issuer and clients, the administrators' role
([Identity](../install/identity.md), [The charts](../install/charts.md)). Native users and administration bundles are never in
the files either, because they decide who may administer. Then the policy sets:

```sql
CREATE POLICY SET platform     CONTAINS (all);
CREATE POLICY SET profile      CONTAINS (bootstrap);
CREATE POLICY SET scripts      CONTAINS (scripts);
CREATE POLICY SET sales_model  CONTAINS (objects) IN (CATALOG sales);
CREATE POLICY SET sales_access CONTAINS (grants)  IN (CATALOG sales);
```

`all` holds neither the cluster profile nor the scripts: both run as the node, so they are named apart.

**The cluster profile**: what every node attaches and runs at its start.

```sql
-- cluster/profile.sql
CLUSTER INSTALL EXTENSION postgres_scanner FROM core;
CLUSTER ATTACH '' AS sales_pg (TYPE postgres, SECRET sales_pg_login);
CLUSTER SET SOURCES GRANTED IN GROUP bi;
CLUSTER SET acl_max_result_rows = 1000000 IN GROUP bi;
```

- A source names its secret in tresor, never a credential.
- With `SOURCES GRANTED` a group's nodes hold the sources its roles read, so a new grant needs no change here.
- A new source or extension reaches the running nodes at their next tick; a setting and a node script wait for a restart.
- **The nodes themselves** are not policy: a resource group says whom to serve and with what limits, and the node group that
  serves it - its size, image and scaling - is made [in the console](../console.md) or as a
  [`HugrNodeGroup`](../reference/resources.md).

**The policy**, everything a role is made of:

```sql
-- platform/groups.sql
CREATE RESOURCE GROUP bi (max_sessions 50) COMMENT 'Dashboards and people';

-- platform/roles.sql
CREATE ROLE analyst;
ALTER ROLE analyst SET COMMENT 'Reads the sales marts';
GRANT RESOURCE GROUP bi TO ROLE analyst;
GRANT FUNCTION CATEGORY base TO ROLE analyst;
GRANT FUNCTION CATEGORY readers TO ROLE analyst AS USER;    -- files, with the user's own secrets
MAP GROUP 'sales-analysts' FROM CLIENT corp_app TO ROLE analyst;

-- platform/domains.sql: a new domain is these lines
CREATE VIRTUAL CATALOG sales COMMENT 'Orders and customers';
CREATE ROLE sales_owner;
GRANT CATALOG sales TO ROLE sales_owner WITH (select, manage);
GRANT SOURCE sales_pg TO ROLE sales_owner;
```

The last two lines confine the domain: its owners define objects in `sales` only, and only over the source they were granted.
The catalog is in the administrators' set, so no change in a domain's files can remove it.

**Session scripts** run as the node, so they have a set of their own:

```sql
-- scripts/analyst.sql
ALTER ROLE analyst SET SESSION SCRIPT $$
  SET VARIABLE region = 'eu';
$$ ON ERROR CONTINUE;
```

## What domain owners do

They describe their catalog, and write a comment for each object: people and agents find data by it.

```sql
-- domains/sales/model/orders.sql
CREATE VIRTUAL TABLE sales.orders AS sales_pg.public.orders COLUMNS (id, region, phone) COMMENT 'One row per order';
COMMENT ON VIRTUAL TABLE sales.orders COLUMN region IS 'Sales region: eu, us';
CREATE VIRTUAL VIEW sales.by_region AS
    SELECT region, count(*) AS orders FROM sales_pg.public.orders GROUP BY region;
CREATE VIRTUAL TABLE FUNCTION sales.orders_of(region VARCHAR) AS
    SELECT id FROM sales_pg.public.orders WHERE region = acl_arg(1);    -- the first argument
```

Name the columns: a column added to the source is then not published by itself.

## What access owners do

```sql
-- domains/sales/access/analyst.sql
GRANT TABLE sales.orders TO ROLE analyst WITH (select) MASK (phone AS NULL) COMMENT 'phones are masked';
GRANT VIEW sales.by_region TO ROLE analyst WITH (select);
GRANT OBJECT sales.orders_of TO ROLE analyst WITH (select);    -- a table function
```

- **Grant objects or schemas, not the whole catalog**, where new tables must be decided on. `GRANT CATALOG sales … WITH
  (select)` opens every table the domain adds later.
- **Check the role's name in the plan.** A grant to a role nobody defined is written, and the plan's note says so: the name
  may be misspelt.

## Secrets

**A secret is not policy**, and none is ever in the files, neither its value nor who may use it: `CREATE SECRET` and
`GRANT SECRET` in a file are refused. Both live in tresor
([its statements](https://hugr-lab.github.io/duckdb-acl/management-sql/#secrets)), with its own rights and its own
rotation: a rotated secret changes no file.

| Secret in tresor | Who keeps it | Who may use it |
| --- | --- | --- |
| A source's login | administrators, or the domain that owns the source | the nodes' principal |
| The IdP clients' and the doors' | administrators | the nodes' principal |
| One a role shares, a lake's keys say | administrators | the role: `GRANT SECRET lake TO ROLE analyst` |
| A person's own | that person | the same person |

In the files are the rights that go with them: `GRANT FUNCTION CATEGORY readers TO ROLE analyst AS USER` reads files with
the user's secrets and not the node's, and the `secrets` capability of a role's main catalog lets its people manage secrets.
tresor itself decides whether they may.

So a new source goes in this order: its secret in tresor with `use` for the nodes, `CLUSTER ATTACH` in the profile, `GRANT
SOURCE` to the domain's role, and then the domain's files.

## A change, from the file to the node

1. Somebody opens a pull request in their folder.
2. The pipeline runs `hugr-policy plan` and shows the plan: what is created, changed and removed, with before and after.
3. The folder's reviewer approves: administrators for `platform`, the domain for its model, the access owner for grants.
4. After the merge the pipeline runs `hugr-policy sync`. What removes something needs the plan's id: if the policy or the
   files changed since, it is refused, and the new plan is reviewed.

[`hugr-policy`](https://github.com/hugr-lab/acl-clients/blob/main/docs/policy.md) is a command of the Python package
`hugr-acl`. It reads `hugr-policy.yml` and connects through the front, like any client. The same page has ready pipelines
for Azure DevOps and Gitea, and how each signs in without a secret.

**The order.** The sets of one repository are one plan and one transaction, so a table and the grants on it come and go
together. Repositories apart are synced apart. To add: the profile, `platform`, the model, the access. To remove: the other
way round, since a sync that would take another set's grant with it is refused and names the grant.

**A change by hand**, to close access in a hurry, say, is not forbidden. The next plan shows it, and a sync puts the files'
state back, so bring the change into the files.

**A policy that is there already** becomes files by `hugr-policy export --set <set>`. The first sync then adopts what it
finds and changes nothing. What a file cannot say, a role that administers for one, is listed and stays as it is.

## Whose rights the pipeline has

A role is given one set, and needs no administration bundle:

```sql
CREATE ROLE sales_check;
CREATE ROLE sales_sync;
GRANT PLAN ON POLICY SET sales_model  TO ROLE sales_check;    -- a pull request
GRANT PLAN ON POLICY SET sales_access TO ROLE sales_check;
GRANT SYNC ON POLICY SET sales_model  TO ROLE sales_sync;     -- the protected branch
GRANT SYNC ON POLICY SET sales_access TO ROLE sales_sync;
GRANT SOURCE sales_pg TO ROLE sales_check;
GRANT SOURCE sales_pg TO ROLE sales_sync;
```

- **Two identities, not one.** A pull request edits the pipeline's own file, so its job may only `PLAN`, and the identity
  that may `SYNC` is out of its reach.
- These roles are written by hand, not in the files: a role with a right to a set administers. For the same reason a
  client's token reaches one by `MAP … FROM CLIENT` alone, never as `ROLES CONSTANT`.
- **Two sets need a bundle too**: `profile` the `cluster` one, and `platform` the `policy` one, since it hands out `manage`,
  which the right to a set does not include.

:::warning The right is as wide as the set
Whoever syncs a set of `grants` may open its catalogs to any role, and `scripts` and `bootstrap` run SQL as the node. The
review of the folder is the approval, so protect the branch, and keep the pipelines of `platform`, `profile` and `scripts`
with the administrators.
:::

What the right leaves out is in duckdb-acl's
[The right to a set](https://hugr-lab.github.io/duckdb-acl/management-sql/#the-right-to-a-set).

## A backup

Files hold what people decided. They do not hold the issuers, the clients, the administrators and what nobody put in a set.
The whole policy, the cluster profile included, is one statement through the front, and any client keeps its lines in a file:

```sql
BACKUP POLICY;
```

The way back is into a new policy, on nodes of the same version. The query runs as the node, with the node's secrets:

```sql
RESTORE POLICY FROM (SELECT content FROM read_text('s3://backups/policy.jsonl'));
```

The nodes take the restored roles, grants and sources by themselves; a setting that needs a restart waits for the groups'
restart. A policy that already holds objects, grants or profile items of its own refuses a restore.

Both need `passthrough`. Users of the node's own and secrets are in tresor, and are backed up with it. The details are in
[Backing up and restoring a policy](https://hugr-lab.github.io/duckdb-acl/management-sql/#backing-up-and-restoring-a-policy).
