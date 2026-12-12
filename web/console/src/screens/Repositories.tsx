// The platform's extension sources and store (spec 021): what the orchestrator fetches from, verifies and re-signs for
// the whole fleet, and the sets the groups load from. A source's credential is a tresor secret: created and granted in
// tresor (the mounted console, as the person), named here - this page has no field for a credential.
import { useState } from 'react'
import { Header, Problem, Refresh, Stat, Status, messageOf } from '../components/ui'
import { useApp, useLoad } from '../lib/context'
import { mountTokens } from '../lib/mounts'
import type { ExtensionSource, ExtensionSourceWrite, Extensions } from '../lib/types'

const field = 'h-10 w-full rounded-sm border border-ink-muted bg-surface px-3 text-sm text-ink'

function authStatus(s: ExtensionSource) {
  switch (s.authState) {
    case 'public':
      return <Status mark="ok">public</Status>
    case 'usable':
      return <Status mark="ok">{s.auth}</Status>
    case 'not_granted':
      return <Status mark="half">{s.auth}: not granted to the orchestrator</Status>
    case 'missing':
      return <Status mark="half">{s.auth}: no such secret</Status>
    default:
      return <Status mark="off">{s.auth || '-'}</Status>
  }
}

/** the grant tresor needs for the orchestrator to read a source's secret: one call, as the person, through the mount */
async function grant(base: string, token: string, secret: string, role: string): Promise<string | undefined> {
  const res = await fetch(`${base}/v1/secrets/${encodeURIComponent(secret)}/grants/hugr-orchestrator`, {
    method: 'PUT', credentials: 'omit', cache: 'no-store',
    headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
    body: JSON.stringify({ principal: `role:${role}`, verbs: ['use'] }),
  })
  if (res.ok) return undefined
  if (res.status === 403) return `You may not grant this secret: ask a tresor administrator to grant use of "${secret}" to role:${role}.`
  return `tresor answered ${res.status}.`
}

function SourceEditor({ data, onSaved }: { data: Extensions; onSaved: () => void }) {
  const { api } = useApp()
  const [rows, setRows] = useState<ExtensionSourceWrite[]>(data.sources.map((s) => ({
    name: s.name, url: data.known[s.name] === s.url ? '' : s.url, keys: s.keys === 'discovery' || data.known[s.name] ? '' : s.keys,
    auth: s.auth })))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string>()
  const set = (i: number, k: keyof ExtensionSourceWrite, v: string) =>
    setRows((r) => r.map((row, j) => (j === i ? { ...row, [k]: v } : row)))
  const save = async () => {
    setBusy(true)
    setError(undefined)
    try {
      await api.writeSources(rows.map((r) => ({ name: r.name.trim(), url: r.url?.trim() || undefined,
        keys: r.keys || undefined, auth: r.auth?.trim() || undefined })))
      onSaved()
    } catch (e) {
      setError(messageOf(e))
    } finally {
      setBusy(false)
    }
  }
  return (
    <section aria-labelledby="edit-h" className="panel flex flex-col gap-4 px-8 py-6">
      <h2 id="edit-h" className="text-lg font-semibold">Change the sources</h2>
      <p className="text-sm text-ink-muted">A source decides what code the orchestrator signs for the whole fleet. core and community are duckdb's own; a protected source names its tresor secret (type http), never a credential.</p>
      <table className="w-full border-collapse">
        <thead><tr><th className="th">Name</th><th className="th">URL</th><th className="th">Keys</th><th className="th">tresor secret</th><th className="th" /></tr></thead>
        <tbody>
          {rows.map((r, i) => (
            <tr key={i}>
              <td className="td"><input aria-label="Name" className={field} value={r.name} onChange={(e) => set(i, 'name', e.target.value)} spellCheck={false} /></td>
              <td className="td"><input aria-label="URL" className={field} value={r.url ?? ''} placeholder={data.known[r.name] ?? 'https://'}
                onChange={(e) => set(i, 'url', e.target.value)} spellCheck={false} /></td>
              <td className="td">
                <select aria-label="Keys" className={field} value={r.keys ?? ''} onChange={(e) => set(i, 'keys', e.target.value)}>
                  <option value="">{data.known[r.name] ? 'its own' : 'discovery'}</option>
                  <option value="core">duckdb core</option>
                  <option value="community">duckdb community</option>
                </select>
              </td>
              <td className="td"><input aria-label="tresor secret" className={field} value={r.auth ?? ''} placeholder="public"
                onChange={(e) => set(i, 'auth', e.target.value)} spellCheck={false} /></td>
              <td className="td"><button type="button" className="btn-outline" onClick={() => setRows((x) => x.filter((_, j) => j !== i))}>Remove</button></td>
            </tr>
          ))}
        </tbody>
      </table>
      {error && <p role="alert" className="text-sm text-danger">{error}</p>}
      <div className="flex gap-3">
        <button type="button" className="btn-outline" onClick={() => setRows((x) => [...x, { name: '' }])}>Add a source</button>
        <button type="button" className="btn-primary" disabled={busy} onClick={save}>Save the sources</button>
      </div>
    </section>
  )
}

export function Repositories() {
  const { api, rights, config, session } = useApp()
  const page = useLoad(() => api.extensions(), [api])
  const [editing, setEditing] = useState(false)
  const [note, setNote] = useState<string>()
  const data = page.data
  const tresor = config.mounts.tresor
  const grantTo = async (secret: string) => {
    if (!tresor || !data) return
    setNote(undefined)
    try {
      const token = await mountTokens(config, session)(tresor.audience)
      setNote((await grant(tresor.base, token, secret, data.role)) ?? `Granted: role:${data.role} may use "${secret}".`)
      page.reload()
    } catch (e) {
      setNote(messageOf(e))
    }
  }
  return (
    <>
      <Header title="Repositories"
        lead="The sources the orchestrator fetches extensions from. It verifies each as duckdb does, re-signs it with the platform's key and writes it into the store the nodes load from - a node installs nothing by itself."
        actions={
          <div className="flex flex-wrap items-center gap-4">
            <Refresh at={page.at} loading={page.loading} onClick={page.reload} />
            {rights.scale && data && <button type="button" className="btn-outline" onClick={() => setEditing((x) => !x)}>Change the sources</button>}
          </div>
        } />
      {page.error !== undefined && <Problem error={page.error} />}
      {data && editing && <SourceEditor data={data} onSaved={() => { setEditing(false); page.reload() }} />}
      {note && <p role="status" className="text-sm">{note}</p>}
      {data && (
        <>
          <section aria-label="The store" className="panel flex flex-wrap gap-x-16 gap-y-4 px-8">
            <Stat label="The groups move to" value={<span className="mono">{data.target || '-'}</span>} />
            <Stat label="Every group runs" value={<span className="mono">{data.rolled || '-'}</span>} />
            <Stat label="Signing key" value={<span className="mono">{data.signing ? data.signing.slice(0, 19) + '…' : '-'}</span>} />
          </section>
          {data.reason && <p role="alert" className="text-sm text-danger">{data.reason}</p>}
          {data.missing.length > 0 && (
            <ul aria-label="What the newest set lacks" className="text-sm text-danger">
              {data.missing.map((m) => <li key={m}>{m}</li>)}
            </ul>
          )}
          <section aria-labelledby="sources-h" className="flex flex-col gap-4">
            <h2 id="sources-h" className="text-[22px] font-semibold leading-[30px]">Sources</h2>
            <table className="w-full border-collapse">
              <thead><tr><th className="th">Name</th><th className="th">URL</th><th className="th">Keys</th><th className="th">Auth</th><th className="th">Last fetch</th></tr></thead>
              <tbody>
                {data.sources.map((s) => (
                  <tr key={s.name}>
                    <td className="td font-semibold">{s.name}</td>
                    <td className="td mono">{s.url}</td>
                    <td className="td">{s.keys}</td>
                    <td className="td">
                      <div className="flex flex-col gap-2">
                        {authStatus(s)}
                        {s.auth && tresor && (s.authState === 'missing' || s.authState === 'not_granted') && (
                          <div className="flex flex-wrap gap-2">
                            {s.authState === 'missing' && (
                              <a className="btn-outline" href={`/secrets/create/secret?${new URLSearchParams({ type: 'http', name: s.auth })}`}>
                                Create in tresor
                              </a>
                            )}
                            <button type="button" className="btn-outline" onClick={() => grantTo(s.auth)}>Grant to the orchestrator</button>
                          </div>
                        )}
                      </div>
                    </td>
                    <td className="td text-sm">{s.lastFetch ? `${s.lastFetch.outcome}${s.lastFetch.reason ? ': ' + s.lastFetch.reason : ''}` : '-'}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </section>
          <section aria-labelledby="keys-h" className="flex flex-col gap-4">
            <h2 id="keys-h" className="text-[22px] font-semibold leading-[30px]">Signing keys</h2>
            <table className="w-full border-collapse">
              <thead><tr><th className="th">Key</th><th className="th">tresor secret</th><th className="th">First seen</th><th className="th">State</th></tr></thead>
              <tbody>
                {data.keys.map((k) => (
                  <tr key={k.fingerprint}>
                    <td className="td mono">{k.fingerprint}</td>
                    <td className="td">{k.secret}</td>
                    <td className="td">{k.firstSeen}</td>
                    <td className="td">{k.fingerprint === data.signing ? 'signs' : k.retirable ? 'no set needs it: it may be retired' : 'listed'}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </section>
          <section aria-labelledby="sets-h" className="flex flex-col gap-4">
            <h2 id="sets-h" className="text-[22px] font-semibold leading-[30px]">Sets</h2>
            {data.sets.map((set) => (
              <details key={set.id} className="rounded-md border border-line px-4 py-3" open={set.id === data.target}>
                <summary className="cursor-pointer">
                  <span className="mono">{set.id}</span> - {set.groups.length > 0 ? `run by ${set.groups.join(', ')}` : 'run by no group'}
                  {set.reason && <span className="text-ink-muted"> - {set.reason}</span>}
                </summary>
                <table className="mt-3 w-full border-collapse">
                  <thead><tr><th className="th">Extension</th><th className="th">Platform</th><th className="th">Source</th><th className="th">Version</th><th className="th">Fetched</th></tr></thead>
                  <tbody>
                    {set.entries.map((e) => (
                      <tr key={e.platform + e.name}>
                        <td className="td">{e.name}</td>
                        <td className="td">{e.platform}</td>
                        <td className="td">{e.source}</td>
                        <td className="td mono">{e.footer_version}{e.version ? ` (asked ${e.version})` : ''}</td>
                        <td className="td">{e.fetched_at}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </details>
            ))}
          </section>
        </>
      )}
    </>
  )
}
