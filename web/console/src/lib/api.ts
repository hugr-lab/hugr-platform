// The console's API client (spec 003): the nodes' token as the bearer, nothing cached, never a cookie. A 401 renews
// the token once and retries; a second one ends the session (the page shows the sign-in).
import type { Answer, AuditEvent, BootstrapPage, ClusterPage, Config, Fleet, GroupPatch, GroupPolicy, GrantForm, GrantRead, GrantWritten, GroupSources, InventoryPage, MemoryPage, NewGroup, NodePage, PodPage, ProfileChange, ProfileWritten, ResourceGroupForm, ResourceGroupRead, Rights, SessionRow, SessionScriptForm, SessionScriptRead, SessionScriptTried, ViewPage, Extensions, ExtensionSourceWrite, ScriptKind, SourceRefreshed, CacheResetForm, CacheResetsRead } from './types'

export const prefix = '/api/v1/console/'

export class ApiError extends Error {
  constructor(
    public status: number,
    public code: string,
    message: string,
  ) {
    super(message)
  }
}

export interface Tokens {
  getToken(audience: string, how?: { renew?: boolean }): Promise<string>
}

/** what the API answers on a failure: {error, message} */
async function failure(res: Response): Promise<ApiError> {
  try {
    const body = (await res.json()) as { error?: string; message?: string }
    return new ApiError(res.status, body.error ?? 'error', body.message ?? res.statusText)
  } catch {
    return new ApiError(res.status, 'error', res.statusText)
  }
}

/** a path part from the browser, escaped: a label or an id never changes the route */
const part = (s: string) => encodeURIComponent(s)

/** a query string of the pairs, each escaped */
const query = (pairs: Record<string, string>) => new URLSearchParams(pairs).toString()

export class Api {
  constructor(
    private tokens: Tokens,
    private audience: string,
    private onUnauthorized: () => void = () => undefined,
  ) {}

  async request<T>(method: string, path: string, body?: unknown): Promise<T> {
    const send = async (renew: boolean) => {
      const token = await this.tokens.getToken(this.audience, renew ? { renew: true } : undefined)
      return fetch(prefix + path, {
        method,
        headers: { Authorization: `Bearer ${token}`, ...(body === undefined ? {} : { 'Content-Type': 'application/json' }) },
        body: body === undefined ? undefined : JSON.stringify(body),
        credentials: 'omit',
        cache: 'no-store',
      })
    }
    let res = await send(false)
    if (res.status === 401) {
      try {
        res = await send(true)
      } catch (e) {
        this.onUnauthorized() // the renewal itself failed: the refresh token is gone or refused
        throw e
      }
      if (res.status === 401) this.onUnauthorized()
    }
    if (!res.ok) throw await failure(res)
    // a write answers without a body (201 a group made, 204 a change): nothing to read
    const text = await res.text()
    if (text === '') return undefined as T
    return JSON.parse(text) as T
  }

  me = () => this.request<{ rights: Rights }>('GET', 'me')
  fleet = () => this.request<Fleet>('GET', 'groups')
  scale = (group: string, replicas: number) => this.request<void>('PATCH', `groups/${part(group)}`, { replicas })
  /** spec 011 stage 4: manual, or auto between min and max with an idle time ("30m") */
  setScaling = (group: string, scaling: { mode: 'manual' | 'auto'; min?: number; max?: number; idle?: string }) => // a manual group may keep its bounds
    this.request<void>('PATCH', `groups/${part(group)}`, { scaling })
  restart = (group: string) => this.request<void>('PATCH', `groups/${part(group)}`, { restart: true })
  // spec 006: the groups themselves, and a group's place in the policy
  createGroup = (group: NewGroup) => this.request<void>('POST', 'groups', group)
  changeGroup = (group: string, patch: GroupPatch) => this.request<void>('PATCH', `groups/${part(group)}`, patch)
  deleteGroup = (group: string) => this.request<void>('DELETE', `groups/${part(group)}`)
  groupPolicy = (group: string) => this.request<GroupPolicy>('GET', `groups/${part(group)}/policy`)
  // spec 010: what a node of the group starts with
  groupBootstrap = (group: string) => this.request<BootstrapPage>('GET', `groups/${part(group)}/bootstrap`)
  changeProfile = (change: ProfileChange) => this.request<ProfileWritten>('POST', 'cluster/profile', change)
  // spec 007 stage 2b: a group's sources, and a repair the node wrote run by hand (the browser names the source only)
  groupSources = (group: string) => this.request<GroupSources>('GET', `groups/${part(group)}/sources`)
  // the repair as shown: the console runs the node's text only while it is the same
  repairGroupSource = (group: string, source: string, repair: string) =>
    this.request<ProfileWritten>('POST', `groups/${part(group)}/sources/repair`, { source, repair })
  addToPolicy = (group: string, roles: string[], isDefault: boolean) =>
    this.request<GroupPolicy>('POST', `groups/${part(group)}/policy`, isDefault ? { roles, default: true } : { roles })
  // the resource group the page shows: one that changed since (kubectl) is refused, never another dropped
  removeFromPolicy = (group: string, resourceGroup: string) =>
    this.request<void>('DELETE', `groups/${part(group)}/policy`, { resourceGroup })
  node = (label: string) => this.request<NodePage>('GET', `nodes/${part(label)}`)
  sessions = (label: string) => this.request<{ sessions: SessionRow[] }>('GET', `nodes/${part(label)}/sessions`)
  endSession = (label: string, id: string) =>
    this.request<unknown>('POST', `nodes/${part(label)}/sessions/${part(id)}/end`)
  drain = (label: string) => this.request<Answer>('POST', `nodes/${part(label)}/drain`)
  resume = (label: string) => this.request<Answer>('POST', `nodes/${part(label)}/resume`)
  signOut = () => this.request<void>('POST', 'sign-out')
  // round 2
  pod = (label: string) => this.request<PodPage>('GET', `nodes/${part(label)}/kubernetes`)
  memory = (label: string) => this.request<MemoryPage>('GET', `nodes/${part(label)}/memory`)
  inventory = (label: string) => this.request<InventoryPage>('GET', `nodes/${part(label)}/inventory`)
  logs = (label: string, previous: boolean, lines: number) =>
    this.request<{ text: string }>('GET', `nodes/${part(label)}/logs?previous=${previous}&lines=${lines}`)
  events = (label: string) => this.request<{ events: AuditEvent[] }>('GET', `nodes/${part(label)}/events`)
  tracing = (label: string, id: string, change: { audit?: string; profile?: string }) =>
    this.request<void>('POST', `nodes/${part(label)}/sessions/${part(id)}/tracing`, change)
  cluster = () => this.request<ClusterPage>('GET', 'cluster')
  // spec 007: the policy's pages - a view filtered by its columns, a read function by the node's own names
  policyView = (view: string, filters: Record<string, string> = {}, offset = 0, limit = 500) =>
    this.request<ViewPage>('GET', `policy/views/${part(view)}?${query({ ...filters, offset: String(offset), limit: String(limit) })}`)
  // spec 007 stage 2c: the grant editor - the grant as it stands (with its version), its statements, the write, the check
  grantRead = (level: string, role: string, catalog: string, target = '') =>
    this.request<GrantRead>('GET', `policy/grant?${query({ level, role, catalog, ...(target ? { target } : {}) })}`)
  grantPreview = (form: GrantForm, version: string) => this.request<GrantWritten>('POST', 'policy/grant/preview', { form, version })
  // the statements shown: written only while the form composes exactly those
  grantWrite = (form: GrantForm, version: string, statements: string[]) =>
    this.request<GrantWritten>('POST', 'policy/grant', { form, version, statements })
  grantCheck = (form: GrantForm) => this.request<ViewPage>('POST', 'policy/grant/check', form)
  // spec 013: a resource group - read with its version, its statements shown, then written as shown
  resourceGroupRead = (name: string) => this.request<ResourceGroupRead>('GET', `policy/resource-group?${query({ name })}`)
  resourceGroupPreview = (form: ResourceGroupForm, version: string) =>
    this.request<GrantWritten>('POST', 'policy/resource-group/preview', { form, version })
  resourceGroupWrite = (form: ResourceGroupForm, version: string, statements: string[]) =>
    this.request<GrantWritten>('POST', 'policy/resource-group', { form, version, statements })
  // spec 016: a session script - read with its version, its statement shown, written as shown; tried first
  sessionScriptRead = (group: string, role: string, kind: ScriptKind = 'session') =>
    this.request<SessionScriptRead>('GET', `policy/session-script?${query(kind === 'call' ? { group, role, kind } : { group, role })}`)
  sessionScriptPreview = (form: SessionScriptForm, version: string) =>
    this.request<GrantWritten>('POST', 'policy/session-script/preview', { form, version })
  sessionScriptWrite = (form: SessionScriptForm, version: string, statements: string[]) =>
    this.request<GrantWritten>('POST', 'policy/session-script', { form, version, statements })
  sessionScriptTry = (form: SessionScriptForm, session: { role: string; group: string }) =>
    this.request<SessionScriptTried>('POST', 'policy/session-script/try', { form, session })
  policySources = () => this.request<{ sources: string[] }>('GET', 'policy/sources')
  // spec 025: a source's metadata cache reset on every node (duckdb-acl spec 214), the cluster bundle's
  sourceRefresh = (database: string, scope: { schema?: string; table?: string }) =>
    this.request<SourceRefreshed>('POST', `policy/sources/${part(database)}/refresh`, scope)
  // spec 025 part 2: each attached catalog's cache reset scripts, read on a node of the group; written by the policy bundle
  sourceCacheResets = (group: string) =>
    this.request<CacheResetsRead>('GET', `policy/source-cache-resets${group ? `?${query({ group })}` : ''}`)
  sourceCacheResetPreview = (form: CacheResetForm, version: string) =>
    this.request<GrantWritten>('POST', 'policy/source-cache-reset/preview', { form, version })
  sourceCacheResetWrite = (form: CacheResetForm, version: string, statements: string[]) =>
    this.request<GrantWritten>('POST', 'policy/source-cache-reset', { form, version, statements })
  // spec 021: the extension sources and the store - read by the fleet's readers, the sources written by the cluster
  extensions = () => this.request<Extensions>('GET', 'extensions')
  writeSources = (sources: ExtensionSourceWrite[]) => this.request<void>('PUT', 'extensions/sources', { sources })
  policyCall = (fn: string, args: Record<string, string>, limit = 5000) =>
    this.request<ViewPage>('GET', `policy/functions/${part(fn)}?${query({ ...args, limit: String(limit) })}`)
}

/** the config the sign-in needs, unauthenticated */
export async function loadConfig(): Promise<Config> {
  const res = await fetch(prefix + 'config', { credentials: 'omit', cache: 'no-store' })
  if (!res.ok) throw await failure(res)
  return (await res.json()) as Config
}
