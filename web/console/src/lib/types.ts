// The console's API (spec 003), as internal/console answers it.

export interface Link {
  kind: 'telemetry' | 'lineage'
  name: string
  url: string
}

export interface Mount {
  base: string
  audience?: string
  tenant?: string
}

export interface Config {
  platform: string
  issuer: string
  clientID: string
  scopes: string[]
  audiences: { nodes: string; tresor: string; kista?: string }
  mounts: Record<string, Mount>
  links: Link[]
  /** where the clients reach the front (spec 030), when the installer gave it */
  front?: { host: string; flightPort: number; quackPort: number; tdsPort?: number; internalCA: boolean }
}

export interface Rights {
  fleet: boolean
  sessions: boolean
  endSession: boolean
  drain: boolean
  resume: boolean
  tracing: boolean
  scale: boolean
  /** a group's place in the policy (spec 006): the policy bundle's, the node judges each write again */
  policy: boolean
  infrastructure: boolean
  events: boolean
  /** a node against the cluster's profile, the profile's items, a node's items: a cluster node's views only */
  drift: boolean
  profile: boolean
  effective: boolean
  /** the node's boot in its order, platform.bootstrap_order() (the cluster bundle's, spec 015) */
  order: boolean
  /** "cluster" (hugr-node's) or "standalone", as the node said */
  deployment: string
  bundles: string[]
  /** the platform views and functions the person reads and calls (console_info's my_views, my_functions): spec 007 */
  views: string[]
  functions: string[]
}

/** a page of a policy view's rows, or a read function's answer (spec 007) */
export interface ViewPage {
  columns: string[]
  rows: Record<string, unknown>[]
  total: number
  /** the view held more than the console reads: total counts what it read */
  truncated?: boolean
}

export interface NodeInfo {
  label: string
  ready: boolean
  serving: boolean
  leaseAge: number | null
  current: boolean
  sessions: number
  seatsLeft: number
  admitting: boolean
  draining: boolean
  target: number
  applied: number
  needsRestart: boolean
  usage: Usage | null
  /** how far its pod has got; null when the pods were not read */
  pod: PodState | null
}

/** a node's pod as Kubernetes says it: made and not serving yet, serving, going away, or not starting as it is */
export interface PodState {
  state: 'starting' | 'running' | 'stopping' | 'failing' | 'ended'
  phase: string
  reason?: string
  message?: string
  restarts: number
  created?: string
}

export interface Usage {
  cpuMilli: number
  memoryBytes: number
}

export interface Identity {
  serviceAccount: string
  subject: string
  clientID: string
  tresor: string
  tlsName: string
}

export interface Condition {
  type: string
  status: string
  reason: string
  message: string
}

export interface Group {
  name: string
  size: string
  replicas: number
  readyReplicas: number
  resourceGroup: string
  resourceGroupKnown: boolean | null
  profile: {
    target: number; applied: number; needsRestart: string[]
    /** what fails on the group's nodes now (spec 015): a source a script holds detached, a script awaiting its retry;
     * failingMore past the list */
    failing: FailingItem[]; failingMore: number
  }
  lost: string[]
  restartedAt?: string
  conditions: Condition[]
  scaling: {
    mode: 'manual' | 'auto'; min?: number; max?: number; idle?: string
    last?: { at: string; from: number; to: number; reason: string }
    /** the node drained for the scale-down: no new connection, it goes once idle */
    drained?: string
    /** the policy's default group: it keeps one node whatever its min */
    keepsOne?: boolean
  }
  identity: Identity
  memoryLimitBytes: number
  /** the quack door beside Flight, and a stopping node's wait for its sessions (spec 006) */
  quack: boolean
  drainSeconds: number
  /** what the group's Deployment says stops its pods */
  problem?: string
  nodes: NodeInfo[]
}

export interface Fleet {
  plan: { maxNodes: number; sizes: string[] }
  groups: Group[]
  /** whether the console makes a group, and the subject a new group's identity trusts (its prefix) */
  newGroup: { available: boolean; subjectPrefix: string }
  /** the orchestrator's audit export (spec 022); absent when the platform names no destination */
  telemetry?: { healthy: boolean; lastError?: string; dropped: number }
}

/** `POST groups` (spec 006): the identity is given - an existing one's client id */
export interface NewGroup {
  name: string
  size: string
  replicas: number
  clientID: string
  quack: boolean
  drainSeconds?: number
  resourceGroup?: string
}

/** one field of a group a `PATCH groups/{g}` changes */
export type GroupPatch = { replicas: number } | { restart: true } | { size: string } | { quack: boolean } |
  { drainSeconds: number }

/** a group's place in the policy, as a node answers it for the person */
export interface GroupPolicy {
  resourceGroup: string
  inPolicy: boolean
  default: boolean
  roles: string[]
  bound: string[]
}

export interface NodePage {
  kubernetes: NodeInfo
  group: string
  load: Record<string, unknown> | null
  loadError?: string
}

export interface SessionRow {
  id: string
  subject: string
  roles: string[] | null
  door: string
  idle_seconds: number | null
  expires_at: string | null
  audit_level: string | null
  audit_level_source: string | null
  profile_level: string | null
  profile_source: string | null
  groups: string[] | null
  charged_group: string | null
}

/** one read of a page made of several: its rows, or what the node said instead */
export interface Part {
  rows: Record<string, unknown>[]
  error?: string
}

export interface PodPage {
  phase: string
  startedAt: string | null
  nodeName: string
  podIP: string
  image: string
  imageID: string
  restarts: number
  lastTermination: { reason: string; exitCode: number; finishedAt: string } | null
  requests: Usage
  limits: Usage
  usage: Usage | null
  usageError?: string
  /** the metrics API has not sampled the pod yet: asked again shortly */
  usagePending?: boolean
  certificateExpiry: string | null
  events: { type: string; reason: string; message: string; count: number; last: string }[]
}

export interface MemoryPage {
  tags: Part
  error?: string
}

/** what a node of a group is handed at its entry (spec 010): the operator's document, as the node receives it */
export interface BootstrapDocument {
  version: number
  node_group: string
  node_label: string
  tresor: { host: string; identity: { issuer: string; client_id: string; scope?: string } }
  repository: { name: string; prefix: string }
  catalog: { secret: string; schema: string; migrate?: boolean }
  heartbeat: { interval_seconds: number }
  first_policy?: {
    issuer: { name: string; url: string; audiences: string[]; roles_claim: string }
    clients: { name: string; client_id: string }[]
    administrators: string
    resource_groups: { name: string; default?: boolean }[]
  }
}

/** an item a node reports failing (spec 015): the reason is the node's - the script's name and the error's class */
export interface FailingItem {
  node: string
  kind: string
  name: string
  reason?: string
}

/** one change of the cluster's profile (spec 010 stage 2): a CLUSTER statement's fields; group scopes it to a resource group */
export interface ProfileChange {
  action: 'install' | 'update' | 'remove' | 'attach' | 'detach' | 'set' | 'reset' | 'sources' | 'reset-sources' |
    'add-script' | 'alter-script' | 'drop-script'
  extension?: string
  version?: string
  repository?: string
  path?: string
  alias?: string
  type?: string
  secret?: string
  readOnly?: boolean
  lineage?: string
  dependsOn?: string[]
  cascade?: boolean
  force?: boolean
  /** attached on its first read, not at bootstrap; detached after `idle` unused ('30 min') - an attach's or a set's */
  lazy?: boolean
  idle?: string
  /** a group's source set (hugr-node spec 035): the aliases its nodes attach, or all (lazy only) */
  sources?: string[]
  all?: boolean
  /** the set is what the group's roles are granted, kept by the nodes (hugr-node spec 071) */
  granted?: boolean
  setting?: string
  value?: string
  /** a boot script's (hugr-node spec 047, spec 015): its name, place, the source it follows, its SQL (a literal the
   * console never reads), its policy on error */
  script?: string
  place?: Place
  source?: string
  sql?: string
  onError?: Policy
  group?: string
  comment?: string
}

/** where a boot script runs */
export type Place = 'before_sources' | 'after_source' | 'after_sources'
/** what a node does when a boot script fails */
export type Policy = 'fail_node' | 'continue' | 'detach_source' | 'retry'

/** a group's sources (spec 007 stage 2b, hugr-node spec 035): its set - none = every source of the cluster and of the
 * group - and the check: each source its roles reach or the set lists, with the node's repair for one left out */
export interface GroupSources {
  resourceGroup: string
  set: SourceSet | null
  rows: GroupSource[]
  /** the profile's sources for the group's nodes: the cluster's and the group's own - what a set may list */
  profile: string[]
  /** the check could not be read: the set is still shown, and may still be changed */
  checkError?: string
}

export interface SourceSet {
  all: boolean
  /** the sources the group's roles are granted, followed by the nodes; absent from an older console */
  granted?: boolean
  names: string[]
  lazy: boolean
  /** 0 = never detached for idleness (or the source's own idle time) */
  idleSeconds: number
}

export interface GroupSource {
  source: string
  roles: string[]
  /** null: the group's set lists none (no set, all lazy, or granted); false: its nodes do not attach it, `repair` what to run */
  listed: boolean | null
  /** another group's own source: the profile does not attach it for this group (its repair an ATTACH … IN GROUP) */
  elsewhere?: boolean
  repair?: string
}

/** a grant as the editor writes it (spec 007 stage 2c): a catalog, schema or object grant; caps null = unstated */
export interface GrantForm {
  level: 'catalog' | 'schema' | 'object'
  op?: 'write' | 'revoke'
  role: string
  catalog: string
  /** the schema's path or the object's name in the catalog */
  target?: string
  caps: string[] | null
  main?: boolean
  rls?: string
  versions?: string
  /** an object grant's COLUMNS test (duckdb-acl spec 158): all, only these, every one but these */
  columns?: { mode: 'all' | 'only' | 'except'; names: string[] }
  masks?: { column: string; mask: string }[]
  into?: string
  virtualOnly?: boolean
  comment?: string
  /** read only: COLUMNS or MASK the node could not read - written anew it would widen, so it is only revoked */
  unreadable?: boolean
  /** read only: a catalog grant's column list of an older build */
  legacyColumns?: boolean
}

export interface GrantRead {
  exists: boolean
  grant: GrantForm
  version: string
}

/** the statements an edit writes, what each answered, and the one the node refused */
export interface GrantWritten {
  statements: string[]
  /** null: the statement ran and the node answered no (ok, message) - never read as done */
  answers: (Answer | null)[]
  /** unknown: the node did not answer in time or was not reached for it - it may have been written */
  refused?: { index: number; message: string; unknown?: boolean }
}

/** what a management statement answers (duckdb-acl spec 179): ok, and what the node says beside it - a false says what
 * did not happen (a resume of a node that was not draining), a message a count or a hint */
export interface Answer {
  ok: boolean
  message: string
}

/** what the node did: the profile's version after it, how the change reaches the nodes, the writing node, its answer */
export interface ProfileWritten extends Answer {
  version: number
  class: string
  appliedHere: boolean
  node: string
}

export interface BootstrapPage {
  document: BootstrapDocument
  /** false: the operator refuses it now, and a node of the group does not start; refused says why */
  served: boolean
  refused?: string
}

export interface InventoryPage {
  extensions: Part
  drift: Part
  effective: Part
  /** the node's boot in its order: pos, step, sql (spec 015) */
  order: Part
}

export interface AuditEvent {
  ts: string
  seq: number
  kind: string
  level: string | null
  door: string | null
  session: string | null
  subject: string | null
  roles: string[] | null
  statement: string | null
  verdict: string | null
  reason_code: string | null
  rows: number | null
  duration_us: number | null
  correlation_id: string | null
  traceparent: string | null
  detail: string | null
}

export interface ClusterPage {
  profile: Part
  lineage: { node: string; row?: Record<string, unknown>; error?: string }[]
  links: Link[]
}

/** spec 013: a resource group's limits, each a whole number as text (a BIGINT: a number rounds past 2^53) - null is
 * unnamed, the node's setting */
export interface ResourceGroupLimits {
  window_start: string | null
  window_max: string | null
  batch_bytes: string | null
  max_result_rows: string | null
  queue_priority: string | null
  max_sessions: string | null
}

/** a resource group as the editor writes it, and as the console reads one back */
export interface ResourceGroupForm {
  name: string
  limits: ResourceGroupLimits
  comment: string
  default: boolean
  roles: string[]
  op?: 'write' | 'drop'
}

/** the group as the node holds it (with its version), the roles the policy has, the default group, the groups of nodes
 * serving it */
export interface ResourceGroupRead {
  exists: boolean
  group: ResourceGroupForm
  version: string
  roles: string[]
  defaultIs?: string
  nodeGroups: string[]
  /** the bound roles whose grant of the group has a session script (spec 016): a revoke drops it */
  scripted: string[]
}

/** spec 016: a session's script (duckdb-acl spec 181) as the editor writes it - a group's (role ''), a role's (group
 * ''), a role's grant of the group (both) */
export interface SessionScriptForm {
  group: string
  role: string
  /** spec 025: a user context script (duckdb-acl spec 212) is kind call; none is a session script */
  kind?: ScriptKind
  sql: string
  onError: 'fail' | 'continue'
  op?: 'set' | 'drop'
}

/** an owner's two scripts: the session's (spec 016) and the user context script, run on every call (spec 025) */
export type ScriptKind = 'session' | 'call'

/** spec 025: a source's cache reset on every node - the node that wrote it, and what it named */
export interface SourceRefreshed {
  node: string
  database: string
  schema?: string
  table?: string
}

/** spec 025 part 2: one level of a catalog's cache reset scripts (duckdb-acl spec 215) - its script (shown false: the
 * node shows this reader no script, the policy bundle's alone; '' resets nothing at that level), and whether it is the
 * catalog's own or its extension's default */
export interface CacheResetLevel {
  level: 'TABLE' | 'SCHEMA' | 'SOURCE'
  sql: string
  shown: boolean
  origin: 'set' | 'default'
}

/** a physical catalog as the node lists it: its extension's type ('' when not attached there), its levels, and the
 * version an edit is made from */
export interface CacheResetSource {
  database: string
  type: string
  attached: boolean
  levels: CacheResetLevel[]
  version: string
}

/** `GET policy/source-cache-resets?group=`: the node that answered, its group, and its catalogs */
export interface CacheResetsRead {
  node: string
  group: string
  sources: CacheResetSource[]
}

/** a level's edit: its script set ('' resets nothing there) or back to the default; group is the one read */
export interface CacheResetForm {
  group: string
  database: string
  level: CacheResetLevel['level']
  op: 'set' | 'default'
  sql: string
}

/** the script as stored (with its version), and the sessions a trial may be of: for a group's script its roles, for a
 * role's the groups it is served on */
export interface SessionScriptRead {
  exists: boolean
  sql: string
  onError: '' | 'fail' | 'continue'
  version: string
  roles: string[]
  groups: string[]
}

/** a trial's answer (duckdb-acl spec 183): the node that ran it, and one row per script that ran, then the session's */
export interface SessionScriptTried {
  node: string
  group: string
  rows: Record<string, unknown>[]
}


/** spec 021: a source the orchestrator fetches from - names and a URL, its credential a tresor secret's name */
export interface ExtensionSource {
  name: string
  url: string
  keys: string
  auth: string
  /** public, usable, missing, not_granted */
  authState: string
  lastFetch: { at: string; outcome: string; reason: string } | null
}

export interface ExtensionEntry {
  name: string
  platform: string
  source: string
  version?: string
  footer_version: string
  source_key: string
  signed_by: string
  sha256: string
  size: number
  fetched_at: string
}

/** `GET extensions` (spec 021): the sources, the keys and the store's sets */
export interface Extensions {
  sources: ExtensionSource[]
  target: string
  rolled: string
  missing: string[]
  reason: string
  signing: string
  keys: { fingerprint: string; secret: string; firstSeen: string; retirable: boolean }[]
  sets: { id: string; duckdb: string; created: string; from: string; reason: string; groups: string[];
    entries: ExtensionEntry[] }[]
  /** the operator's role in tresor: what "Grant to the orchestrator" grants */
  role: string
  known: Record<string, string>
}

/** a source as the console writes it: no field for a credential */
export interface ExtensionSourceWrite {
  name: string
  url?: string
  keys?: string
  auth?: string
}
