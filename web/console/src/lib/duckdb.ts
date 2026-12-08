// The SQL page's DuckDB (spec 007): duckdb-wasm in a worker of the console's own origin, loaded when the page is first
// used. It attaches the platform as a quack client does: a quack URI has no path, so the client posts to the console's
// own /quack, which forwards to the platform's door. The door's secret comes from tresor (spec 009), which the console
// serves under its own /tresor: the page hands tresor the person's token for tresor and holds no credential of its own.
// The node behind the door judges every statement under the person's token; nothing in the page enforces anything.
import type { AsyncDuckDB, AsyncDuckDBConnection } from '@duckdb/duckdb-wasm'

/** what the page reads of an answer before it cuts it, and says so */
export const ROWS_MAX = 1000
export const BYTES_MAX = 4 << 20

export interface Answer {
  columns: string[]
  /** each value as DuckDB writes it as text (NULL: null) */
  rows: (string | null)[][]
  /** why the answer is not whole: more rows, or more bytes, than the page reads */
  cut?: string
}

interface Opened {
  db: AsyncDuckDB
  conn: AsyncDuckDBConnection
  /** tresor attached on this DuckDB, once */
  attached?: Promise<unknown>
  /** the door attached on this DuckDB: the person's session on a node, kept between runs */
  door?: Promise<unknown>
}

let opened: Promise<Opened> | undefined
/** whom the page's DuckDB holds tresor for: tresor keeps a door's minted token for its next lookup, whoever asks, so
 * another person gets a DuckDB of their own */
let holder: string | undefined

async function open(): Promise<Opened> {
  const duckdb = await import('@duckdb/duckdb-wasm')
  const wasm = (await import('@duckdb/duckdb-wasm/dist/duckdb-base.wasm?url')).default
  const script = (await import('@duckdb/duckdb-wasm/dist/duckdb-browser-base.worker.js?url')).default
  // quack built with one change (no heartbeat thread without pthreads, duckdb/duckdb-quack#328), the httpfs its HTTP
  // needs and tresor (whose wasm build no release carries yet), shipped with the package and served from the console's
  // own origin: unsigned, as nothing DuckDB signed connects from this build
  const httpfs = (await import('@duckdb/duckdb-wasm/dist/extensions/httpfs.duckdb_extension.wasm?url')).default
  const quack = (await import('@duckdb/duckdb-wasm/dist/extensions/quack.duckdb_extension.wasm?url')).default
  const tresor = (await import('@duckdb/duckdb-wasm/dist/extensions/tresor.duckdb_extension.wasm?url')).default
  const db: AsyncDuckDB = new duckdb.AsyncDuckDB(new duckdb.VoidLogger(), new Worker(script))
  await db.instantiate(wasm)
  await db.open({ path: ':memory:', allowUnsignedExtensions: true })
  const conn = await db.connect()
  // no extension from elsewhere: DuckDB-wasm would fetch a known one it autoloads, and only the CSP would stop it
  await conn.query('SET autoinstall_known_extensions = false')
  await conn.query('SET autoload_known_extensions = false')
  for (const extension of [httpfs, quack, tresor]) {
    await conn.query(`LOAD ${literal(new URL(extension, window.location.href).href)}`)
  }
  // nothing changes the page's DuckDB after this: no LOAD, no setting (the person's text never runs here anyway)
  await conn.query('SET lock_configuration = true')
  return { db, conn }
}

/** the page's DuckDB ended: the next run opens one afresh */
function close() {
  const was = opened
  opened = undefined
  holder = undefined
  void was?.then(({ db }) => db.terminate()).catch(() => undefined)
}

/** whether the page's DuckDB must end before this token's run: it holds tresor for another person, or the token names
 * nobody (an opaque one: every run its own) */
export const changes = (holding: string | undefined, who: string) => holding !== undefined && (who === '' || who !== holding)

/** the token's iss|sub, read and never verified (the page only tells one person from another); '' when it names none */
export function personOf(token: string): string {
  try {
    const part = (token.split('.')[1] ?? '').replace(/-/g, '+').replace(/_/g, '/')
    const claims = JSON.parse(atob(part.padEnd(Math.ceil(part.length / 4) * 4, '=')))
    return typeof claims.iss === 'string' && typeof claims.sub === 'string' ? `${claims.iss}|${claims.sub}` : ''
  } catch {
    return ''
  }
}

/** the platform's door as quack names it: the console's own host and port */
export function doorURI(location: { hostname: string; port: string; protocol: string }): string {
  const port = location.port || (location.protocol === 'https:' ? '443' : '80')
  return `quack:${location.hostname}:${port}`
}

/** tresor as the console serves it (spec 009): the console's own origin, under /tresor */
export function tresorService(location: { host: string }): string {
  return `tresor:${location.host}/tresor`
}

/** the catalog the page attaches tresor as: the door's secret is found in its storage */
export const TRESOR = 'hugr_tresor'

/** the door's secret DuckDB would use, if tresor's (which_secret's storage); else what the platform must give */
export function doorSecret(uri: string, storages: string[]): string {
  if (storages.some((s) => s.toLowerCase() === TRESOR)) return TRESOR
  throw new Error(`tresor serves you no secret for ${uri}: the door's secret (hugr_door) must name it in its scope ` +
    '(the install\'s door.scopes) and grant you its use (door.grants)')
}

/** a value as an SQL string literal of the page's own DuckDB */
export const literal = (s: string) => `'${s.replaceAll("'", "''")}'`

/** the catalog the page attaches the door as: the person's session on a node, kept between runs - a USE, a SET, a temp
 * table, a transaction stay with it; the text runs as written, its ACL NATIVE markers the person's own */
export const DOOR = 'hugr_door'

/** how long the node keeps the session between two runs: the page's quack sends no heartbeat (no thread in wasm), so
 * its lease is renewed only by a run - quack's default of 60 s ended a session a person thought over a minute about.
 * The node's own idle rule (acl_session_idle_timeout, 900 s by default) ends it instead */
export const DOOR_LEASE_SECONDS = 900

/** the door's ATTACH: TLS as the page's own (quack goes without it to a local address by default, and the console's
 * origin is https); the token is the door's secret's, found by its scope */
export const attachDoor = (uri: string, https: boolean) =>
  `ATTACH IF NOT EXISTS ${literal(uri)} AS ${DOOR} (TYPE quack, disable_ssl ${!https}, ` +
  `heartbeat_timeout ${DOOR_LEASE_SECONDS})`

/** a session the node no longer knows (ended, idle past its lease, moved): quack says so at PREPARE, before running
 * anything - so the run attaches again and asks once more */
export const sessionGone = (e: unknown) => /connect again/i.test(String((e as Error)?.message ?? e))

/** the text's size in bytes, as UTF-8 */
const encoder = new TextEncoder()
const size = (v: string | null) => (v === null ? 4 : encoder.encode(v).length)

/** takes the row into the answer while it is within the page's bounds; false once cut, the cut said */
function admit(out: Answer, row: (string | null)[], used: { bytes: number }): boolean {
  if (out.rows.length === ROWS_MAX) {
    out.cut = `the first ${ROWS_MAX} rows`
    return false
  }
  used.bytes += row.reduce((n, v) => n + size(v), 0)
  if (used.bytes > BYTES_MAX) {
    out.cut = `the first ${out.rows.length} rows, ${BYTES_MAX >> 20} MiB`
    return false
  }
  out.rows.push(row)
  return true
}

/** rows of the answer up to the page's bounds: whole rows only, the cut said */
export function bounded(columns: string[], rows: Iterable<(string | null)[]>): Answer {
  const out: Answer = { columns, rows: [] }
  const used = { bytes: 0 }
  for (const row of rows) if (!admit(out, row, used)) break
  return out
}

/** what enter() asks of a connection: its prepared statements and its queries */
export type Conn = Pick<AsyncDuckDBConnection, 'prepare' | 'query'>
/** a DuckDB of the page's as enter() needs it: its connection, and whether tresor is attached there */
export type Seat = { conn: Conn; attached?: Promise<unknown>; door?: Promise<unknown> }

/** hands tresor the person's token (each run: tresor takes the newest at its next call), attaches it once, and finds the
 * door's secret there. The token is a parameter, never in a statement's text (tresor spec 043); the issuer is named,
 * as tresor-server lists every issuer it trusts - the cluster's too. */
export async function enter(seat: Seat, token: string, issuer: string, location: { host: string; hostname: string;
  port: string; protocol: string }): Promise<void> {
  const { conn } = seat
  const service = tresorService(location)
  const uri = doorURI(location)
  const hand = await conn.prepare('FROM tresor_web_token(?, ?, issuer := ?)')
  try {
    await hand.query(service, token, issuer)
  } finally {
    await hand.close()
  }
  seat.attached ??= conn.query(`ATTACH IF NOT EXISTS ${literal(service)} AS ${TRESOR} (ISSUER ${literal(issuer)})`)
    .catch((e) => {
      seat.attached = undefined
      throw e
    })
  await seat.attached
  const which = await conn.prepare("SELECT storage FROM which_secret(?, 'quack')")
  try {
    const found = await which.query(uri)
    doorSecret(uri, found.toArray().map((r) => String(r.storage)))
  } finally {
    await which.close()
  }
}

/** the door attached once (the person's session), then `send`; a session the node no longer knows is attached again
 * and asked once more - never a statement that ran */
export async function sessionRun<T>(seat: Seat, send: () => Promise<T>,
  location: { hostname: string; port: string; protocol: string } = window.location): Promise<T> {
  const attach = () => {
    seat.door ??= seat.conn.query(attachDoor(doorURI(location), location.protocol === 'https:'))
      .catch((e) => {
        seat.door = undefined
        throw e
      })
    return seat.door
  }
  await attach()
  try {
    return await send()
  } catch (e) {
    if (!sessionGone(e)) throw e
    seat.door = undefined
    await seat.conn.query(`DETACH DATABASE IF EXISTS ${DOOR}`)
    await attach()
    return await send()
  }
}

/** runs the statement through the platform's door, as the person: the door's secret is tresor's, a token tresor mints
 * for the person (spec 009). DuckDB writes every value as text (a DECIMAL's scale, a date, a list, a 64-bit integer as
 * they are); the answer is read batch by batch and the read stops at the page's bounds. */
export async function run(sql: string, tresorToken: string, issuer: string): Promise<Answer> {
  const who = personOf(tresorToken)
  if (changes(holder, who)) close()
  opened ??= open().catch((e) => {
    opened = undefined
    throw e
  })
  const seat = await opened
  const { conn } = seat
  holder = who
  await enter(seat, tresorToken, issuer, window.location)
  const statement = await conn.prepare('SELECT COLUMNS(*)::VARCHAR FROM ' +
    `(FROM quack_query_by_name(?, ?) LIMIT ${ROWS_MAX + 1})`)
  try {
    const reader = await sessionRun(seat, () => statement.send(DOOR, sql))
    let columns: string[] = []
    const rows = async function* () {
      for await (const batch of reader) {
        columns = batch.schema.fields.map((f) => f.name)
        for (let r = 0; r < batch.numRows; r++) {
          // by index: a column named toJSON or constructor is a column, never the row's method
          yield columns.map((_c, i) => {
            const v = batch.getChildAt(i)?.get(r)
            return v === null || v === undefined ? null : String(v)
          })
        }
      }
    }
    const out: Answer = { columns: [], rows: [] }
    const used = { bytes: 0 }
    for await (const row of rows()) if (!admit(out, row, used)) break
    out.columns = columns.length ? columns : reader.schema.fields.map((f) => f.name)
    return out
  } finally {
    await statement.close()
  }
}
