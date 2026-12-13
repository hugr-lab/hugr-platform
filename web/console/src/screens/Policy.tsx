// The policy, read (spec 007 stage 1): the pages follow the DBeaver client's tree - catalogs, roles, the identity, the
// function categories, the resource groups, the sources. Each part is offered by what the person reads.
import { useState, type ReactNode } from 'react'
import { Link, NavLink, Navigate, useParams } from 'react-router-dom'
import { Crumbs, Header, Problem, messageOf } from '../components/ui'
import { Rows, Section, ViewTable } from '../components/ViewTable'
import { useApp, useLoad } from '../lib/context'
import { calls, caps, grantColumns, grantMasks, policyParts, reads } from '../lib/policy'
import type { CacheResetLevel, CacheResetSource, GrantForm, ViewPage } from '../lib/types'
import { StepSql } from './Bootstrap'
import { GrantDialog } from './GrantDialog'
import { ResourceGroupDialog } from './ResourceGroupDialog'
import { SessionScriptDialog, ownerOf } from './SessionScriptDialog'
import { CacheResetDialog } from './CacheResetDialog'

const enc = encodeURIComponent

/** a catalog grant's caps: NULL is every data capability; an object grant's: NULL inherits the catalog grant's */
const grantCaps = (column: string, value: unknown) =>
  column === 'caps' ? caps(value, 'unstated: every data capability')
    : column === 'versions' ? (value ?? 'current') as string : undefined
const objectCaps = (column: string, value: unknown) =>
  column === 'caps' ? caps(value, "inherited: the catalog grant's")
    : column === 'versions' ? (value ?? "inherited: the catalog grant's") as string : undefined
/** an object grant: its caps and versions as above, its COLUMNS and MASK as the grant writes them (spec 158) */
const objectGrant = (column: string, value: unknown) =>
  column === 'columns' ? grantColumns(value) : column === 'masks' ? grantMasks(value) : objectCaps(column, value)
const answerCaps = (column: string, value: unknown) => (column === 'caps' ? caps(value, '-') : undefined)

function PartsNav() {
  const { rights } = useApp()
  return (
    <nav aria-label="The policy's parts" className="flex flex-wrap gap-1 border-b border-line">
      {policyParts.filter((p) => p.offered(rights)).map((p) => (
        <NavLink key={p.path} to={`/policy/${p.path}`}
          className={({ isActive }) => `px-4 py-2 text-sm font-semibold ${isActive ? 'border-b-2 border-ink' : 'text-ink-muted'}`}>
          {p.label}
        </NavLink>
      ))}
    </nav>
  )
}

function Frame({ title, lead, crumbs, children }: { title: string; lead?: string; crumbs?: { label: string; to?: string }[];
  children: ReactNode }) {
  return (
    <>
      <Crumbs items={crumbs ?? [{ label: 'Policy' }]} />
      <Header title={title} lead={lead} />
      <PartsNav />
      {children}
    </>
  )
}

/** /policy: the first part the person reads */
export function PolicyHome() {
  const { rights } = useApp()
  const first = policyParts.find((p) => p.offered(rights))
  return first ? <Navigate to={`/policy/${first.path}`} replace /> : <Problem error={new Error('your rights read none of the policy')} />
}

/** a part's page, only when the person reads it: otherwise the first part they do */
export function Part({ path, children }: { path: string; children: ReactNode }) {
  const { rights } = useApp()
  const part = policyParts.find((p) => p.path === path)
  return part?.offered(rights) ? <>{children}</> : <PolicyHome />
}

/** a page of one object (a catalog, a role): drawn anew for another, so nothing picked on one shows on the next */
export function Keyed({ page: Page }: { page: (props: { name: string }) => ReactNode }) {
  const { name = '' } = useParams()
  return <Page key={name} name={name} />
}

export function Catalogs() {
  return (
    <Frame title="Catalogs" lead="The access-control policy, read on a node under your sign-in. What you see is what your rights read.">
      <ViewTable view="catalogs" title="Virtual catalogs"
        link={(c, row) => c === 'catalog' ? <Link className="link" to={`/policy/catalogs/${enc(String(row.catalog))}`}>{String(row.catalog)}</Link> : undefined} />
    </Frame>
  )
}

/** a button that picks one of a list: pressed while picked */
function Pick({ name, picked, onPick }: { name: string; picked: boolean; onPick: () => void }) {
  return <button type="button" className="link text-left" aria-pressed={picked} onClick={onPick}>{name}</button>
}

/** a grant the editor opens: a new one of a level, or one of a row */
type Editing = { level: GrantForm['level']; role?: string; target?: string }

export function Catalog({ name }: { name: string }) {
  const { rights, api } = useApp()
  const [object, setObject] = useState<string>()
  const [fn, setFn] = useState<string>()
  const [checks, setChecks] = useState(0)
  const [editing, setEditing] = useState<Editing>()
  // the grants' tables read again after a write
  const [written, setWritten] = useState(0)
  const at = { catalog: name }
  // who may grant may check (duckdb-acl spec 122): the editor is offered with check_grant, the node judges each write
  const grants = calls(rights, 'check_grant')
  const edit = (level: GrantForm['level'], target: string) => (c: string, row: Record<string, unknown>) =>
    grants && c === 'role' ? (
      <button type="button" className="link text-left" aria-label={`Edit the grant of ${String(row.role)}${target ? ` on ${String(row[target])}` : ''}`}
        onClick={() => setEditing({ level, role: String(row.role), target: target ? String(row[target]) : undefined })}>{String(row.role)}</button>
    ) : undefined
  const add = (level: GrantForm['level'], text: string) => grants && (
    <div><button type="button" className="btn-outline" onClick={() => setEditing({ level })}>{text}</button></div>
  )
  return (
    <Frame title={name} crumbs={[{ label: 'Policy', to: '/policy/catalogs' }, { label: name }]}>
      {calls(rights, 'check_catalog') && reads(rights, 'catalogs') && reads(rights, 'grants') && (
        <div>
          <button type="button" className="btn-outline" onClick={() => setChecks((n) => n + 1)}>
            {checks ? 'Check again' : 'Check the catalog against its sources'}
          </button>
        </div>
      )}
      {checks > 0 && <CallTable key={checks} title="What the check found" load={() => api.policyCall('check_catalog', { catalog: name })} />}
      {reads(rights, 'relations') && (
        <ViewTable view="relations" filters={at} title="Tables and views" columns={['name', 'form', 'phys', 'rls', 'comment']}
          link={(c, row) => c === 'name' ? <Pick name={String(row.name)} picked={object === row.name} onPick={() => setObject(String(row.name))} /> : undefined} />
      )}
      {object && reads(rights, 'relation_columns') && (
        <>
          <ViewTable key={object} view="relation_columns" filters={{ ...at, relation: object }} title={`Declared columns of ${object}`}
            columns={['pos', 'name', 'expr', 'nullable']} />
          <p className="text-sm text-ink-muted">An object that declares no list exposes its source's columns, narrowed by each role's grant.</p>
        </>
      )}
      {reads(rights, 'keys') && <ViewTable view="keys" filters={at} title="Keys" columns={['object', 'kind', 'pos', 'column']} />}
      {reads(rights, 'schemas') && <ViewTable view="schemas" filters={at} title="Schemas" columns={['path', 'phys_path', 'origin', 'comment']} />}
      {reads(rights, 'functions') && (
        <ViewTable view="functions" filters={at} title="Functions" columns={['name', 'kind', 'form', 'target', 'params', 'comment']}
          link={(c, row) => c === 'name' && reads(rights, 'function_columns')
            ? <Pick name={String(row.name)} picked={fn === row.name} onPick={() => setFn(String(row.name))} /> : undefined} />
      )}
      {fn && <ViewTable key={fn} view="function_columns" filters={{ ...at, function: fn }} title={`Parameters and columns of ${fn}`}
        columns={['kind', 'pos', 'name', 'type', 'nullable', 'comment']} />}
      {reads(rights, 'references') && <ViewTable view="references" filters={at} title="References" columns={['name', 'from_object', 'to_object', 'cardinality', 'optional', 'comment']} />}
      {reads(rights, 'grants') && <ViewTable key={`g${written}`} view="grants" filters={at} title="Catalog grants" columns={['role', 'is_main', 'caps', 'rls', 'versions']} format={grantCaps} link={edit('catalog', '')} />}
      {reads(rights, 'grants') && add('catalog', 'Grant the catalog')}
      {reads(rights, 'schema_grants') && <ViewTable key={`s${written}`} view="schema_grants" filters={at} title="Schema grants" columns={['role', 'schema_path', 'caps', 'inherited', 'into', 'virtual_only']} format={objectCaps}
        link={(c, row) => row.inherited ? undefined : edit('schema', 'schema_path')(c, row)} />}
      {reads(rights, 'schema_grants') && add('schema', 'Grant a schema')}
      {reads(rights, 'object_grants') && <ViewTable key={`o${written}`} view="object_grants" filters={at} title="Object grants" columns={['role', 'object', 'caps', 'rls', 'columns', 'masks', 'versions']} format={objectGrant} link={edit('object', 'object')} />}
      {reads(rights, 'object_grants') && add('object', 'Grant an object')}
      {editing && <GrantDialog level={editing.level} catalog={name} role={editing.role} target={editing.target}
        onDone={(changed) => { setEditing(undefined); if (changed) setWritten((n) => n + 1) }} />}
    </Frame>
  )
}

/** a read function's answer, when asked: all of it up to the server's page, the cut said */
function CallTable({ title, load }: { title: string; load: () => Promise<ViewPage> }) {
  const answer = useLoad(load, [])
  return (
    <Section title={title}>
      {answer.error !== undefined && <Problem error={answer.error} />}
      {answer.loading && !answer.data && <p className="text-sm text-ink-muted">Reading on a node…</p>}
      {answer.data && <Rows page={answer.data} format={answerCaps} />}
      {answer.data && answer.data.total > answer.data.rows.length && (
        <p className="text-sm text-ink-muted">The first {answer.data.rows.length} of {answer.data.total} rows.</p>
      )}
    </Section>
  )
}

/** a session script's owner the dialog opens on (spec 016): a group's, a role's, a role's grant of a group */
type ScriptOwner = { group?: string; role?: string }

/** a session script in a table: folded past a few lines, with its action when the person writes scripts */
function ScriptCell({ sql, owner, onEdit }: { sql: unknown; owner: ScriptOwner; onEdit?: (o: ScriptOwner) => void }) {
  const set = typeof sql === 'string' && sql !== ''
  return (
    <div className="flex flex-col items-start gap-1">
      {set ? <StepSql sql={sql} /> : <span className="text-ink-muted">none</span>}
      {onEdit && (
        <button type="button" className="link font-sans" aria-label={`Session script of ${ownerOf(owner.group ?? '', owner.role ?? '')}`}
          onClick={() => onEdit(owner)}>{set ? 'Change' : 'Set'}</button>
      )}
    </div>
  )
}

/** what a session of the role runs on a node of a group, in the node's order - the group always named: without one the
 * node answering would decide */
function SessionOrder({ role }: { role: string }) {
  const { api } = useApp()
  const groups = useLoad(() => api.sessionScriptRead('', role), [api, role])
  const [group, setGroup] = useState<string>()
  const picked = group ?? groups.data?.groups[0]
  const order = useLoad(() => (picked ? api.policyCall('session_scripts', { role, group: picked }) : Promise.resolve(undefined)),
    [api, role, picked])
  return (
    <Section title="What a session runs">
      {groups.error !== undefined && <Problem error={groups.error} />}
      {groups.data && groups.data.groups.length === 0 && <p className="text-sm text-ink-muted">The role is in no resource group, and the policy has no default group: its sessions run its own script alone.</p>}
      {groups.data && groups.data.groups.length > 1 && (
        <div className="flex flex-wrap gap-3 text-sm">On the nodes of {groups.data.groups.map((g) => <Pick key={g} name={g} picked={picked === g} onPick={() => setGroup(g)} />)}</div>
      )}
      {order.error !== undefined && <Problem error={order.error} />}
      {order.data && <Rows page={order.data} columns={['pos', 'level', 'group', 'role', 'on_error', 'sql']}
        link={(c, row) => c === 'sql' ? <StepSql sql={String(row.sql ?? '')} /> : undefined} />}
      {order.data && picked && <p className="text-sm text-ink-muted">A session of {role} alone on a node of {picked}; a session of several roles runs each role's.</p>}
    </Section>
  )
}

export function Roles() {
  return (
    <Frame title="Roles">
      <ViewTable view="roles" title="Roles"
        link={(c, row) => c === 'role' ? <Link className="link" to={`/policy/roles/${enc(String(row.role))}`}>{String(row.role)}</Link> : undefined} />
    </Frame>
  )
}

export function Role({ name }: { name: string }) {
  const { rights, api } = useApp()
  const [catalog, setCatalog] = useState<string>()
  // spec 016: the role's session script and its grants' - the policy bundle writes them
  const [script, setScript] = useState<ScriptOwner>()
  const [written, setWritten] = useState(0)
  const edit = rights.policy ? setScript : undefined
  const of = { role: name }
  // the node checks the arguments against these lists: offered only to whom reads them
  const effective = calls(rights, 'effective_rights') && reads(rights, 'roles') && reads(rights, 'catalogs') &&
    reads(rights, 'grants')
  return (
    <Frame title={name} crumbs={[{ label: 'Policy', to: '/policy/roles' }, { label: name }]}>
      {reads(rights, 'grants') && (
        <ViewTable view="grants" filters={of} title="Catalog grants" columns={['catalog', 'is_main', 'caps', 'rls', 'versions']} format={grantCaps}
          link={(c, row) => c === 'catalog' && effective
            ? <Pick name={String(row.catalog)} picked={catalog === row.catalog} onPick={() => setCatalog(String(row.catalog))} />
            : undefined} />
      )}
      {catalog && (
        <CallTable key={catalog} title={`What ${name} reads in ${catalog}`}
          load={() => api.policyCall('effective_rights', { role: name, catalog })} />
      )}
      {effective && !catalog && reads(rights, 'grants') && (
        <p className="text-sm text-ink-muted">Pick a catalog to see what the role reads there, and which grant decides it.</p>
      )}
      {reads(rights, 'role_claims') && <ViewTable view="role_claims" filters={of} title="Default claims" columns={['claim', 'value']} />}
      {reads(rights, 'schema_grants') && <ViewTable view="schema_grants" filters={of} title="Schema grants" columns={['catalog', 'schema_path', 'caps', 'inherited']} format={objectCaps} />}
      {reads(rights, 'object_grants') && <ViewTable view="object_grants" filters={of} title="Object grants" columns={['catalog', 'object', 'caps', 'rls', 'columns', 'masks', 'versions']} format={objectGrant} />}
      {reads(rights, 'admins') && <ViewTable view="admins" filters={of} title="Administration" columns={['scope', 'catalog']} />}
      {reads(rights, 'platform_grants') && <ViewTable view="platform_grants" filters={of} title="Platform grants" columns={['object', 'kind', 'allowed']} />}
      {reads(rights, 'roles') && rights.policy && <ViewTable key={`s${written}`} view="roles" filters={of} title="Session script"
        columns={['session_script', 'session_on_error']}
        link={(c, row) => c === 'session_script' ? <ScriptCell sql={row.session_script} owner={{ role: name }} onEdit={edit} /> : undefined} />}
      {reads(rights, 'role_resource_groups') && <ViewTable key={`g${written}`} view="role_resource_groups" filters={of} title="Resource groups"
        columns={rights.policy ? ['group', 'session_script', 'session_on_error'] : ['group']}
        link={(c, row) => c === 'session_script' ? <ScriptCell sql={row.session_script} owner={{ group: String(row.group), role: name }} onEdit={edit} /> : undefined} />}
      {rights.policy && calls(rights, 'session_scripts') && reads(rights, 'roles') && reads(rights, 'resource_groups') &&
        <SessionOrder key={`o${written}`} role={name} />}
      {script && <SessionScriptDialog group={script.group} role={script.role}
        onDone={(changed) => { setScript(undefined); if (changed) setWritten((n) => n + 1) }} />}
    </Frame>
  )
}

export function Identity() {
  const { rights } = useApp()
  return (
    <Frame title="Identity">
      {reads(rights, 'issuers') && <ViewTable view="issuers" title="Issuers" />}
      {reads(rights, 'clients') && <ViewTable view="clients" title="Clients" />}
      {reads(rights, 'role_mappings') && <ViewTable view="role_mappings" title="Role mappings" />}
    </Frame>
  )
}

export function FunctionCategories() {
  const { rights } = useApp()
  return (
    <Frame title="Functions">
      {reads(rights, 'function_categories') && <ViewTable view="function_categories" title="Function categories" />}
      {reads(rights, 'function_category_members') && <ViewTable view="function_category_members" title="Members" />}
      {reads(rights, 'function_grants') && <ViewTable view="function_grants" title="Function grants" />}
    </Frame>
  )
}

export function ResourceGroups() {
  const { rights } = useApp()
  // spec 013: the policy bundle edits them (the node judges each write: an unrestricted manage)
  const [editing, setEditing] = useState<string>()
  const [written, setWritten] = useState(0)
  const [script, setScript] = useState<ScriptOwner>()
  const edits = rights.policy
  return (
    <Frame title="Resource groups">
      {edits && <div><button type="button" className="btn-outline" onClick={() => setEditing('')}>New resource group</button></div>}
      {reads(rights, 'resource_groups') && <ViewTable key={`r${written}`} view="resource_groups" title="Resource groups"
        link={(c, row) => {
          if (c === 'session_script') {
            return <ScriptCell sql={row.session_script} owner={{ group: String(row.group) }} onEdit={edits ? setScript : undefined} />
          }
          return edits && c === 'group' ? (
            <button type="button" className="link text-left" aria-label={`Edit the resource group ${String(row.group)}`}
              onClick={() => setEditing(String(row.group))}>{String(row.group)}</button>
          ) : undefined
        }} />}
      {reads(rights, 'role_resource_groups') && <ViewTable key={`b${written}`} view="role_resource_groups" title="Roles in them"
        link={(c, row) => c === 'session_script'
          ? <ScriptCell sql={row.session_script} owner={{ group: String(row.group), role: String(row.role) }} onEdit={edits ? setScript : undefined} />
          : undefined} />}
      {script && <SessionScriptDialog group={script.group} role={script.role}
        onDone={(changed) => { setScript(undefined); if (changed) setWritten((n) => n + 1) }} />}
      {editing !== undefined && <ResourceGroupDialog name={editing}
        onDone={(changed) => { setEditing(undefined); if (changed) setWritten((n) => n + 1) }} />}
    </Frame>
  )
}

/** spec 025: a source's metadata caches reset on every node (duckdb-acl spec 214) - after a change made outside acl
 * (a migration, an ETL tool), which no node's extension saw. A pipeline calls the same route with its own token. */
function SourceRefresh({ source }: { source?: string }) {
  const { api } = useApp()
  const [database, setDatabase] = useState(source ?? '')
  const [schema, setSchema] = useState('')
  const [table, setTable] = useState('')
  const [busy, setBusy] = useState(false)
  const [done, setDone] = useState<string>()
  const [error, setError] = useState<string>()
  const [picked, setPicked] = useState(source)
  if (source !== picked) {
    // a source picked above names the one to refresh
    setPicked(source)
    setDatabase(source ?? '')
  }
  const field = 'h-11 w-full rounded-sm border border-ink-muted bg-surface px-3 text-base text-ink'
  const lacks = !database.trim() ? 'Name the source.' : table.trim() && !schema.trim() ? "Name the table's schema too." : undefined
  const refresh = async () => {
    setBusy(true)
    setError(undefined)
    setDone(undefined)
    try {
      const out = await api.sourceRefresh(database.trim(), {
        ...(schema.trim() ? { schema: schema.trim() } : {}), ...(table.trim() ? { table: table.trim() } : {}) })
      const what = [out.database, out.schema, out.table].filter(Boolean).join('.')
      setDone(`Every node resets ${what} as it applies the policy's next version (written on ${out.node}).`)
    } catch (e) {
      setError(messageOf(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <Section title="Refresh on every node">
      <p className="text-sm">After a change made outside acl - a migration, an ETL tool, an ACL NATIVE statement - every node resets this source's cache of schemas, tables and columns. A change a principal makes through acl is reset by acl itself.</p>
      <fieldset disabled={busy} className="grid gap-3 sm:grid-cols-3">
        <label className="flex flex-col gap-1 text-sm font-semibold">Source<input className={field} value={database} onChange={(e) => setDatabase(e.target.value)} /></label>
        <label className="flex flex-col gap-1 text-sm font-semibold">Schema (optional)<input className={field} value={schema} onChange={(e) => setSchema(e.target.value)} /></label>
        <label className="flex flex-col gap-1 text-sm font-semibold">Table (optional)<input className={field} value={table} onChange={(e) => setTable(e.target.value)} /></label>
      </fieldset>
      {lacks && database && <p className="text-sm text-ink-muted">{lacks}</p>}
      {done && <p role="status" className="text-sm">{done}</p>}
      {error && <p role="alert" className="rounded-md bg-surface-soft px-4 py-3 text-sm font-medium">{error}</p>}
      <div><button type="button" className="btn-primary" disabled={busy || !!lacks} onClick={refresh}>Refresh on every node</button></div>
    </Section>
  )
}

/** spec 025 part 2: each attached catalog's cache reset scripts (duckdb-acl specs 214, 215), read on a node of the
 * group picked - attached catalogs are a node's own; the policy bundle edits a level */
function CacheResets() {
  const { api, rights } = useApp()
  const fleet = useLoad(() => rights.fleet ? api.fleet() : Promise.resolve(undefined), [api, rights.fleet])
  const [group, setGroup] = useState('')
  const [reloads, setReloads] = useState(0)
  const resets = useLoad(() => api.sourceCacheResets(group), [api, group, reloads])
  const [editing, setEditing] = useState<{ source: CacheResetSource; level: CacheResetLevel }>()
  const field = 'h-11 rounded-sm border border-ink-muted bg-surface px-3 text-base text-ink'
  const groups = fleet.data?.groups.map((g) => g.name) ?? []
  return (
    <Section title="Cache reset scripts">
      <p className="text-sm">What a node runs to reset its cache of a catalog's schemas, tables and columns when a change of that catalog reaches it: a principal's DDL on another node, or a refresh. A catalog's own script replaces its extension's default.</p>
      {groups.length > 0 && (
        <label className="flex max-w-xs flex-col gap-1 text-sm font-semibold">The catalogs of a node of
          <select className={field} value={group} onChange={(e) => setGroup(e.target.value)}>
            <option value="">any group</option>
            {groups.map((g) => <option key={g} value={g}>{g}</option>)}
          </select>
        </label>
      )}
      {resets.error !== undefined && <Problem error={resets.error} />}
      {resets.loading && !resets.data && <p className="text-sm text-ink-muted">Reading on a node…</p>}
      {resets.data && (
        <>
          <p className="text-sm text-ink-muted">Read on {resets.data.node}{resets.data.group ? ` of ${resets.data.group}` : ''}.</p>
          <table className="w-full text-sm">
            <thead><tr className="text-left text-ink-muted"><th>Catalog</th><th>Level</th><th>Script</th><th /></tr></thead>
            <tbody>
              {resets.data.sources.flatMap((src) => src.levels.map((l, i) => (
                <tr key={`${src.database}.${l.level}`} className="align-top">
                  <td className="pr-3">{i === 0 && (
                    <span>{src.database}{src.type ? <span className="text-ink-muted"> ({src.type})</span> : ''}{!src.attached && <span className="text-ink-muted"> - not attached on this node</span>}</span>
                  )}</td>
                  <td className="pr-3">{l.level}</td>
                  <td className="pr-3">
                    {!l.shown ? <span className="text-ink-muted">not shown</span>
                      : l.sql === '' ? <span className="text-ink-muted">nothing at this level</span>
                        : <span className="mono break-all">{l.sql}</span>}
                    <span className="ml-2 rounded-sm bg-surface-soft px-2 py-0.5 text-xs">{l.origin === 'set' ? 'set' : 'default'}</span>
                  </td>
                  <td>{rights.policy && l.shown && (
                    <button type="button" className="link" aria-label={`Edit the ${l.level} reset of ${src.database}`}
                      onClick={() => setEditing({ source: src, level: l })}>Edit</button>
                  )}</td>
                </tr>
              )))}
            </tbody>
          </table>
          {resets.data.sources.length === 0 && <p className="text-sm text-ink-muted">The node lists no catalog.</p>}
        </>
      )}
      {editing && resets.data && <CacheResetDialog group={resets.data.group} source={editing.source} level={editing.level}
        onDone={(changed) => { setEditing(undefined); if (changed) setReloads((n) => n + 1) }} />}
    </Section>
  )
}

export function Sources() {
  const { api, rights } = useApp()
  const exposures = calls(rights, 'exposures')
  const sources = useLoad(() => exposures ? api.policySources() : Promise.resolve({ sources: [] as string[] }), [api, exposures])
  const [source, setSource] = useState<string>()
  return (
    <Frame title="Sources" lead={exposures
      ? "The node's attached sources, and what of the policy exposes each: relations, aliases and every stored body that names it, per role."
      : 'Refresh a source on every node.'}>
      {rights.infrastructure && <SourceRefresh source={source} />}
      {reads(rights, 'source_cache_resets') && <CacheResets />}
      {exposures && sources.error !== undefined && <Problem error={sources.error} />}
      {exposures && sources.loading && !sources.data && <p className="text-sm text-ink-muted">Reading on a node…</p>}
      {exposures && sources.data && (
        <ul className="flex flex-wrap gap-2">
          {sources.data.sources.map((s) => (
            <li key={s}>
              <button type="button" aria-pressed={source === s} className={source === s ? 'btn-primary' : 'btn-outline'}
                onClick={() => setSource(s)}>{s}</button>
            </li>
          ))}
          {sources.data.sources.length === 0 && <li className="text-sm text-ink-muted">The node has no source attached.</li>}
        </ul>
      )}
      {source && <CallTable key={source} title={`What exposes ${source}`} load={() => api.policyCall('exposures', { source })} />}
    </Frame>
  )
}
