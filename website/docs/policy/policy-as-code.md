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
| Policy set | `platform`; the profile and the scripts apart | `<domain>_model` | `<domain>_access` |
| Do not touch | a domain's tables | grants, roles | roles, tables |

- **The list of roles is the administrators'.** A domain asks for a role, by a pull request to the administrators' files or a
  ticket. They define it, bind it to a resource group and map the identity provider's groups to it. The domain then grants
  to it.
- **A person gets roles from the identity provider**: a group there, a `MAP` here. One person may have several roles.
- **Domain and access owners may be the same people.** Then one set holds both: `CONTAINS (objects, grants)`. It is also
  simpler: a table and the grants on it come and go in one sync.

## The repository

```
cluster/                      administrators: the cluster profile
  profile.sql
platform/                     administrators
  groups.sql  roles.sql  domains.sql
scripts/                      administrators: session scripts, loaded apart
  analyst.sql
domains/sales/model/          the owners of the sales data
  orders.sql
domains/sales/access/         who answers for access to it
  analyst.sql
```

It may be one repository, with a required reviewer for each folder, or one for the platform and one for each domain.

## What administrators do

**Once.** The charts' values and the first policy make the platform: the IdP's issuer and clients, the administrators' role
([Identity](../install/identity.md), [The charts](../install/charts.md)). Native users and administration bundles are never in
the files either, because they decide who may administer. Then the policy sets:

```sql
CREATE POLICY SET platform     CONTAINS (all);
CREATE POLICY SET sales_model  CONTAINS (objects) IN (CATALOG sales);
CREATE POLICY SET sales_access CONTAINS (grants)  IN (CATALOG sales);
```

**The cluster profile**: what every node attaches and runs at its start. It needs the `cluster` bundle.

```sql
-- cluster/profile.sql
CLUSTER INSTALL EXTENSION postgres_scanner FROM core;
CLUSTER ATTACH '' AS sales_pg (TYPE postgres, SECRET sales_pg_login);
CLUSTER SET SOURCES GRANTED IN GROUP bi;
CLUSTER SET acl_max_result_rows = 1000000 IN GROUP bi;
```

- A source names its secret in tresor, never a credential.
- With `SOURCES GRANTED` a group's nodes hold the sources its roles read, so a new grant needs no change here.
- **The profile is in no policy set yet**: these files are run by an administrator, or a pipeline's step, one statement at a
  time, and an item that left the files is taken off by hand (`CLUSTER DETACH`, `RESET`, `DROP SCRIPT`). `platform.cluster_items`
  shows what is there.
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

**Session scripts** run as the node, and no policy set holds them. Keep them in a folder of their own and load it:

```sql
-- scripts/analyst.sql
CREATE ROLE analyst;
ALTER ROLE analyst SET SESSION SCRIPT $$
  SET VARIABLE region = 'eu';
$$ ON ERROR CONTINUE;
```

`LOAD POLICY` writes it, and a later sync of `platform` leaves the script as it is. A script deleted from the folder stays on
the role until `ALTER ROLE … DROP SESSION SCRIPT`.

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
- **Check the role's name in the plan.** A grant to a role nobody defined is accepted, and gives nothing until somebody
  gets a role of that name.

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
2. The pipeline runs `PLAN POLICY SET` and shows the plan: what is created, changed and removed, with before and after.
3. The folder's reviewer approves: administrators for `platform`, the domain for its model, the access owner for grants.
4. After the merge the pipeline runs `SYNC POLICY SET` with the plan's id. If the policy or the files changed since, it is
   refused, and the new plan is reviewed.

The pipeline connects through the front, like any client, with a token of its own. It sends the files as one document, since
the node does not see them. DuckDB makes it:

```sql
SELECT to_json(list({'kind': 'sql', 'file': filename, 'sql': content} ORDER BY filename))
FROM read_text('domains/sales/model/**/*.sql');
```

**The order.** To add: the profile, `platform`, then the model, then the access. To remove a table or a role: the access first,
then the model, `platform`, and the profile last - a sync that would take another
set's grant with it is refused and names the grant. A domain with one set for both has no such order.

**A change by hand**, to close access in a hurry, say, is not forbidden. The next plan shows it, and a sync puts the files'
state back, so bring the change into the files.

## Whose rights the pipeline has

Each line of a sync needs the right its single statement needs.

| Set | The pipeline's role needs |
| --- | --- |
| `<domain>_model` | `manage` on the catalog and `GRANT SOURCE`: the domain's own role is enough |
| the cluster profile | the `cluster` bundle |
| `platform`, `<domain>_access`, session scripts | the `policy` bundle: a catalog's `manage` does not include handing it out |

:::warning The `policy` bundle is the whole policy
A pipeline that holds it can write any grant and any script, and the `cluster` bundle runs SQL as
the node. The set's scope stops a mistake in the files, not somebody who holds the pipeline's credential. Keep that credential with the administrators, run it only from the protected branch,
and let the review of the folder be the access owner's approval. A right to sync one set alone is planned.
:::

Give the pipeline's own role by hand: a role that holds an administration bundle is refused in the files.
