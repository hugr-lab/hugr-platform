// Connect from DBeaver (spec 030): what a person needs to reach the platform from DBeaver - the plugin, the front's
// address, the platform's CA when the front's certificate is its own, and the client the doors sign them in with.
// Nothing here is a secret: the address and the CA are what a client needs before any sign-in, and the client is what
// the door's discovery document serves to anyone.
import { useEffect, useState } from 'react'
import { Check, Copy } from 'lucide-react'
import { useApp } from '../lib/context'

export const UPDATE_SITE = 'https://hugr-lab.github.io/acl-clients/dbeaver/'
export const RELEASES = 'https://github.com/hugr-lab/acl-clients/releases/latest'
export const DOCS = 'https://hugr-lab.github.io/hugr-platform/connect/dbeaver/'

/** a client a door advertises: its name, its id and the flows a driver may run */
export interface AdvertisedClient {
  issuer: string
  name: string
  client_id: string
  flows: string[]
}

/** the clients of the door's discovery document (duckdb-acl spec 062/064), each with its issuer's name */
export function advertisedClients(doc: unknown): AdvertisedClient[] {
  const issuers = (doc as { issuers?: { name?: string; clients?: { name?: string; client_id?: string; flows?: string[] }[] }[] })?.issuers
  if (!Array.isArray(issuers)) return []
  return issuers.flatMap((i) => (Array.isArray(i.clients) ? i.clients : []).map((c) => ({
    issuer: String(i.name ?? ''), name: String(c.name ?? ''), client_id: String(c.client_id ?? ''),
    flows: Array.isArray(c.flows) ? c.flows.map(String) : [],
  })))
}

function CopyField({ label, value }: { label: string; value: string }) {
  const [copied, setCopied] = useState(false)
  return (
    <div className="flex flex-col gap-1">
      <div className="eyebrow">{label}</div>
      <div className="flex flex-wrap items-center gap-2">
        <code className="mono break-all rounded-sm bg-[var(--surface-soft)] px-2 py-1 text-sm">{value}</code>
        <button type="button" className="btn-quiet" aria-label={`Copy ${label}`}
          onClick={() => void navigator.clipboard?.writeText(value).then(() => setCopied(true), () => setCopied(false))}>
          {copied ? <Check size={16} aria-hidden="true" /> : <Copy size={16} aria-hidden="true" />}
        </button>
      </div>
    </div>
  )
}

type Discovery = { kind: 'loading' } | { kind: 'read'; clients: AdvertisedClient[] } | { kind: 'failed' }

export function Connect() {
  const { config, api } = useApp()
  const front = config.front
  const [discovery, setDiscovery] = useState<Discovery>({ kind: 'loading' })
  useEffect(() => {
    let live = true
    // the Flight door's own document, read by the console's server from a node (its discover-auth handshake): every
    // node has that door, as DBeaver uses it
    api.request<{ discovery: unknown }>('GET', 'connect')
      .then((r) => live && setDiscovery({ kind: 'read', clients: advertisedClients(r.discovery).filter((c) => c.client_id && c.flows.length) }))
      .catch(() => live && setDiscovery({ kind: 'failed' }))
    return () => {
      live = false
    }
  }, [api])
  return (
    <div className="flex max-w-[760px] flex-col gap-8">
      <div className="flex flex-col gap-2">
        <h1 className="text-[32px] font-semibold leading-10">Connect from DBeaver</h1>
        <p className="text-ink-muted">
          DBeaver reaches {config.platform} through its front, with the Hugr Platform plugin. You sign in at your
          organisation's identity provider when you connect; DBeaver keeps no password.
        </p>
      </div>

      <section aria-labelledby="connect-plugin" className="flex flex-col gap-3">
        <h2 id="connect-plugin" className="text-xl font-semibold">1. The plugin</h2>
        <p className="text-ink-muted">In DBeaver: <span className="font-semibold">Help → Install New Software → Add</span>, with this update site.</p>
        <CopyField label="Update site" value={UPDATE_SITE} />
        <p className="text-sm text-ink-muted">
          Without access to it, install the release's <span className="mono">acl-dbeaver-*.zip</span> as a local archive:{' '}
          <a className="underline" href={RELEASES} target="_blank" rel="noreferrer">the latest release</a>.
        </p>
      </section>

      <section aria-labelledby="connect-address" className="flex flex-col gap-3">
        <h2 id="connect-address" className="text-xl font-semibold">2. The connection</h2>
        <p className="text-ink-muted"><span className="font-semibold">New Database Connection → Hugr Platform</span>, with this host and port. Nothing else: the door tells the plugin where to sign you in.</p>
        {front ? (
          <div className="flex flex-wrap gap-8">
            <CopyField label="Host" value={front.host} />
            <CopyField label="Port" value={String(front.flightPort)} />
          </div>
        ) : (
          <p role="note" className="text-sm">The platform does not know the front's public address: its installer sets it (<span className="mono">front.address</span>). Ask your administrator for the host and port.</p>
        )}
      </section>

      {front?.internalCA && (
        <section aria-labelledby="connect-ca" className="flex flex-col gap-3">
          <h2 id="connect-ca" className="text-xl font-semibold">3. The platform's certificate authority</h2>
          <p className="text-ink-muted">
            The front's certificate is issued by {config.platform}'s own CA, which your machine does not trust by itself.
            Add it to the system's trust store, or name the file in the connection's driver property <span className="mono">tlsRootCerts</span>.
          </p>
          <a className="btn-outline self-start" href="/api/v1/console/ca.pem" download>Download the CA</a>
        </section>
      )}

      <section aria-labelledby="connect-sign-in" className="flex flex-col gap-3">
        <h2 id="connect-sign-in" className="text-xl font-semibold">{front?.internalCA ? '4.' : '3.'} Signing in</h2>
        {discovery.kind === 'loading' && <p className="text-ink-muted" role="status">Asking the door</p>}
        {discovery.kind === 'failed' && <p role="note" className="text-sm">The door's discovery could not be read here; the plugin reads it when it connects.</p>}
        {discovery.kind === 'read' && discovery.clients.length > 0 && (
          <ul className="flex flex-col gap-1" aria-label="Clients the door signs you in with">
            {discovery.clients.map((c) => (
              <li key={`${c.issuer}/${c.name}`} className="text-sm">
                <span className="mono">{c.name}</span> at <span className="mono">{c.issuer}</span>: {c.flows.join(', ')}
              </li>
            ))}
          </ul>
        )}
        {discovery.kind === 'read' && discovery.clients.length === 0 && (
          <p role="alert" className="text-sm">
            The door advertises no client to sign in with, so DBeaver cannot sign you in yet. The platform's policy needs
            a client with its id and flows: see <a className="underline" href={DOCS} target="_blank" rel="noreferrer">connecting from DBeaver</a>.
          </p>
        )}
      </section>

      {front?.tdsPort && (
        <section aria-labelledby="connect-tds" className="flex flex-col gap-3">
          <h2 id="connect-tds" className="text-xl font-semibold">SQL Server's clients</h2>
          <p className="text-ink-muted">A linked server, Power BI or an ODBC program connects to this server, always encrypted, as a user whose role may use the TDS door.</p>
          <CopyField label="Server" value={`${front.host},${front.tdsPort}`} />
        </section>
      )}
    </div>
  )
}
