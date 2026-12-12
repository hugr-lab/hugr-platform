import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { Api } from '../lib/api'
import type { Session } from '../lib/auth'
import { AppContext } from '../lib/context'
import type { Config, Extensions, Rights } from '../lib/types'
import { Repositories } from './Repositories'

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

const config = { platform: 'corp', audiences: { nodes: 'hugr-nodes', tresor: 'duckdb-secrets' },
  mounts: { tresor: { base: '/tresor', audience: 'duckdb-secrets' } }, links: [], scopes: [] } as unknown as Config
const reader: Rights = { fleet: true, sessions: true, endSession: false, drain: false, resume: false, tracing: false,
  scale: false, policy: false, infrastructure: false, events: false, drift: false, profile: false, effective: false,
  order: false, deployment: 'cluster', bundles: ['observe'], views: [], functions: [] }

const page: Extensions = {
  sources: [
    { name: 'core', url: 'https://extensions.duckdb.org', keys: 'core', auth: '', authState: 'public', lastFetch: null },
    { name: 'kista', url: 'https://kista.example', keys: 'discovery', auth: 'kista-token', authState: 'not_granted', lastFetch: null },
  ],
  target: 'v2.0.1-1', rolled: 'v2.0.1-1', missing: [], reason: '', signing: 'sha256:abc',
  keys: [{ fingerprint: 'sha256:abc', secret: 'hugr-extension-signing', firstSeen: '2026-12-12', retirable: false }],
  sets: [{ id: 'v2.0.1-1', duckdb: 'v2.0.1', created: '2026-12-12', from: '', reason: 'first', groups: ['etl'],
    entries: [{ name: 'httpfs', platform: 'linux_amd64', source: 'core', footer_version: '1.0', source_key: 'sha256:c',
      signed_by: 'sha256:abc', sha256: 'x', size: 1, fetched_at: '2026-12-12' }] }],
  role: 'hugr-orchestrator', known: { core: 'https://extensions.duckdb.org', community: 'https://community-extensions.duckdb.org' },
}

function show(rights: Rights, fetchImpl: (url: string, init?: RequestInit) => Promise<Response>) {
  vi.stubGlobal('fetch', vi.fn(fetchImpl))
  const api = new Api({ getToken: async () => 't' }, 'hugr-nodes')
  const session = { getToken: async () => 'tresor-token' } as unknown as Session
  render(
    <AppContext.Provider value={{ config, session, api, rights }}>
      <MemoryRouter><Repositories /></MemoryRouter>
    </AppContext.Provider>,
  )
}

describe('the repositories page (spec 021)', () => {
  it('shows the sources, the keys and the sets; the cluster right changes the sources', async () => {
    show(reader, async () => new Response(JSON.stringify(page)))
    await waitFor(() => expect(screen.getByText('kista')).toBeTruthy())
    expect(screen.getByText(/not granted to the orchestrator/)).toBeTruthy()
    expect(screen.getByText(/run by etl/)).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Change the sources' })).toBeNull()
    cleanup()
    show({ ...reader, scale: true }, async () => new Response(JSON.stringify(page)))
    await waitFor(() => expect(screen.getByRole('button', { name: 'Change the sources' })).toBeTruthy())
  })
  it('grants the secret to the orchestrator as the person, through tresor', async () => {
    const calls: { url: string; init?: RequestInit }[] = []
    show(reader, async (url, init) => {
      calls.push({ url, init })
      if (url.startsWith('/tresor/')) return new Response('', { status: 200 })
      return new Response(JSON.stringify(page))
    })
    await waitFor(() => expect(screen.getByRole('button', { name: 'Grant to the orchestrator' })).toBeTruthy())
    fireEvent.click(screen.getByRole('button', { name: 'Grant to the orchestrator' }))
    await waitFor(() => expect(screen.getByText(/Granted: role:hugr-orchestrator may use "kista-token"/)).toBeTruthy())
    const grant = calls.find((c) => c.url.startsWith('/tresor/'))!
    expect(grant.url).toBe('/tresor/v1/secrets/kista-token/grants/hugr-orchestrator')
    expect(grant.init?.method).toBe('PUT')
    expect(JSON.parse(String(grant.init?.body))).toEqual({ principal: 'role:hugr-orchestrator', verbs: ['use'] })
    expect((grant.init?.headers as Record<string, string>).Authorization).toBe('Bearer tresor-token')
  })
  it('names the principal when the person may not grant', async () => {
    show(reader, async (url) => (url.startsWith('/tresor/') ? new Response('', { status: 403 }) : new Response(JSON.stringify(page))))
    await waitFor(() => expect(screen.getByRole('button', { name: 'Grant to the orchestrator' })).toBeTruthy())
    fireEvent.click(screen.getByRole('button', { name: 'Grant to the orchestrator' }))
    await waitFor(() => expect(screen.getByText(/ask a tresor administrator to grant use of "kista-token" to role:hugr-orchestrator/)).toBeTruthy())
  })
})
