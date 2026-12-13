// spec 025 part 2: one level of a physical catalog's cache reset script (duckdb-acl specs 214, 215) - the SQL every
// other node runs, as the node, when a change of that catalog reaches it at that level. Read with the catalog's
// version; the server composes the statement, shows it, and runs it only while the catalog's scripts are as read - as
// the resource group and session script editors do.
import { useState } from 'react'
import { Dialog, messageOf } from '../components/ui'
import { ApiError } from '../lib/api'
import { useApp } from '../lib/context'
import type { CacheResetForm, CacheResetLevel, CacheResetSource, GrantWritten } from '../lib/types'
import { Written } from './GrantDialog'

const label = 'text-sm font-semibold'

/** what the script lacks before the server composes it ('' is allowed: nothing at this level) */
export function resetProblem(sql: string): string | undefined {
  if (sql !== '' && !sql.trim()) return 'Write the script, leave it empty to reset nothing at this level, or go back to the default.'
  if (new TextEncoder().encode(sql).length > 64 << 10) return 'The script is at most 64 KiB.'
  // eslint-disable-next-line no-control-regex
  if (/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f-\u009f]/.test(sql)) return 'No control character but a line break and a tab.'
  return undefined
}

export function CacheResetDialog({ group, source, level, onDone }: { group: string; source: CacheResetSource;
  level: CacheResetLevel; onDone: (changed: boolean) => void }) {
  const { api } = useApp()
  const [sql, setSql] = useState(level.sql)
  const [preview, setPreview] = useState<GrantWritten>()
  const [op, setOp] = useState<CacheResetForm['op']>('set')
  const [written, setWritten] = useState<GrantWritten>()
  const [error, setError] = useState<string>()
  const [stale, setStale] = useState(false)
  const [busy, setBusy] = useState(false)
  const form: CacheResetForm = { group, database: source.database, level: level.level, op, sql }
  const problem = resetProblem(sql)
  const run = async (what: () => Promise<void>) => {
    setBusy(true)
    setError(undefined)
    try {
      await what()
    } catch (e) {
      setStale(e instanceof ApiError && e.code === 'resets_changed')
      if (e instanceof ApiError && e.code === 'not_shown') setPreview(undefined)
      setError(messageOf(e))
    } finally {
      setBusy(false)
    }
  }
  const show = (what: CacheResetForm['op']) => run(async () => {
    setPreview(await api.sourceCacheResetPreview({ ...form, op: what }, source.version))
    setOp(what)
  })
  const title = `The ${level.level} reset of ${source.database}`
  if (written) {
    return (
      <Dialog open title={title} onClose={() => onDone(true)}>
        <Written written={written} />
        <p className="text-sm text-ink-muted">Every node runs it from the policy's next version that names a change of {source.database} at this level.</p>
        <div className="flex justify-end"><button type="button" className="btn-primary" onClick={() => onDone(true)}>Done</button></div>
      </Dialog>
    )
  }
  return (
    <Dialog open title={title} onClose={() => onDone(false)}>
      <fieldset disabled={busy} className="flex flex-col gap-4">
        <p className="text-sm">When a change of {source.database} reaches a node at the {level.level.toLowerCase()} level - a principal's DDL elsewhere, or a refresh - the node runs this to reset its cache of the catalog's schemas, tables and columns. It runs as the node: whoever holds the policy bundle may write it, as a session script.</p>
        <p className="text-sm text-ink-muted">{level.origin === 'default'
          ? "Now: the catalog's extension's default."
          : 'Now: the catalog\'s own script.'} <span className="mono">{'${database}'}</span>, <span className="mono">{'${schema}'}</span> and <span className="mono">{'${table}'}</span> in it are replaced by SQL string literals. Leave it empty to reset nothing at this level.</p>
        <div className="flex flex-col gap-2">
          <label htmlFor="cr-sql" className={label}>SQL</label>
          <textarea id="cr-sql" rows={5} className="w-full rounded-sm border border-ink-muted bg-surface px-3 py-2 font-mono text-[13px] leading-[22px] text-ink"
            value={sql} onChange={(e) => { setSql(e.target.value); setPreview(undefined) }} spellCheck={false} />
        </div>
        {preview && (
          <div className="flex flex-col gap-2">
            <div className={label}>The statement</div>
            <pre className="overflow-x-auto rounded-md bg-surface-soft p-4 font-mono text-[13px] leading-[22px]"><code>{preview.statements.join(';\n')}</code></pre>
          </div>
        )}
      </fieldset>
      {problem && op === 'set' && <p className="text-sm text-ink-muted">{problem}</p>}
      {error && <p role="alert" className="rounded-md bg-surface-soft px-4 py-3 text-sm font-medium">{error}</p>}
      <div className="flex flex-wrap justify-end gap-2">
        <button type="button" className="btn-outline" disabled={busy} onClick={() => onDone(stale)}>{stale ? 'Read them again' : 'Cancel'}</button>
        {preview && <button type="button" className="btn-quiet" disabled={busy} onClick={() => setPreview(undefined)}>Back</button>}
        {level.origin === 'set' && !preview && (
          <button type="button" className="btn-quiet" disabled={busy} onClick={() => show('default')}>Back to the default</button>
        )}
        {preview ? (
          <button type="button" className="btn-primary" disabled={busy}
            onClick={() => run(async () => setWritten(await api.sourceCacheResetWrite(form, source.version, preview.statements)))}>
            Write
          </button>
        ) : (
          <button type="button" className="btn-primary" disabled={!!problem || busy}
            onClick={() => show('set')}>Show the statement</button>
        )}
      </div>
    </Dialog>
  )
}
