import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { Api } from '../lib/api'
import type { Session } from '../lib/auth'
import { AppContext } from '../lib/context'
import type { Config, Rights } from '../lib/types'
import { Connect, UPDATE_SITE, advertisedClients } from './Connect'

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

const rights: Rights = { fleet: false, sessions: false, endSession: false, drain: false, resume: false, tracing: false,
  scale: false, policy: false, infrastructure: false, events: false, drift: false, profile: false, effective: false, order: false,
  deployment: 'cluster', bundles: [], views: [], functions: [] }

const desktop = { issuers: [{ name: 'corp', issuer: 'https://idp/realms/corp',
  clients: [{ name: 'desktop', client_id: 'hugr-desktop', flows: ['authcode', 'device'] }] }] }

function show(front: Config['front'], discovery: { status: number; body?: unknown }) {
  const config = { platform: 'corp', audiences: { nodes: 'hugr-nodes' }, mounts: {}, links: [], scopes: [], front } as unknown as Config
  const asked: string[] = []
  vi.stubGlobal('fetch', vi.fn(async (url: string, init?: RequestInit) => {
    asked.push(`${url} ${(init?.headers as Record<string, string>)?.Authorization ?? 'no token'}`)
    return new Response(JSON.stringify(discovery.body ?? {}), { status: discovery.status })
  }))
  const session = { getToken: async (audience: string) => `token-for-${audience}` } as unknown as Session
  render(
    <AppContext.Provider value={{ config, session, api: new Api({ getToken: async () => 't' }, 'hugr-nodes'), rights }}>
      <MemoryRouter><Connect /></MemoryRouter>
    </AppContext.Provider>,
  )
  return asked
}

describe('connect from DBeaver (spec 030)', () => {
  it('reads the clients a discovery document advertises', () => {
    expect(advertisedClients(desktop)).toEqual([{ issuer: 'corp', name: 'desktop', client_id: 'hugr-desktop', flows: ['authcode', 'device'] }])
    expect(advertisedClients({})).toEqual([])
    expect(advertisedClients({ issuers: [{ name: 'corp' }] })).toEqual([])
  })

  it('shows the plugin, the address, the CA and the advertised client', async () => {
    const asked = show({ host: 'hugr.example.org', flightPort: 32010, quackPort: 9494, internalCA: true }, { status: 200, body: desktop })
    expect(screen.getByText(UPDATE_SITE)).toBeTruthy()
    expect(screen.getByText('hugr.example.org')).toBeTruthy()
    expect(screen.getByText('32010')).toBeTruthy()
    expect(screen.getByRole('link', { name: 'Download the CA' }).getAttribute('href')).toBe('/api/v1/console/ca.pem')
    await waitFor(() => expect(screen.getByRole('list', { name: 'Clients the door signs you in with' }).textContent)
      .toContain('desktop at corp: authcode, device'))
    // the door's own document, through the console's origin with the person's token for the nodes (the console's quack
    // mount lets only a signed-in person through) - never a request elsewhere
    expect(asked).toEqual(['/.well-known/quack-auth Bearer token-for-hugr-nodes'])
  })

  it('says the platform does not know its address, offers no CA for the administrator\'s certificate', async () => {
    show(undefined, { status: 200, body: desktop })
    expect(screen.getByText(/does not know the front's public address/)).toBeTruthy()
    expect(screen.queryByRole('link', { name: 'Download the CA' })).toBeNull()
    cleanup()
    show({ host: 'hugr.example.org', flightPort: 443, quackPort: 8443, internalCA: false }, { status: 200, body: desktop })
    expect(screen.getByText('443')).toBeTruthy()
    expect(screen.queryByRole('link', { name: 'Download the CA' })).toBeNull()
    await waitFor(() => expect(screen.getByRole('list', { name: 'Clients the door signs you in with' }).textContent)
      .toContain('desktop at corp'))
  })

  it('warns when the door advertises no client to sign in with', async () => {
    show({ host: 'h', flightPort: 32010, quackPort: 9494, internalCA: false },
      { status: 200, body: { issuers: [{ name: 'corp', clients: [{ name: 'console', client_id: 'c', flows: [] }] }] } })
    await waitFor(() => expect(screen.getByRole('alert').textContent).toContain('advertises no client'))
  })

  it('says the discovery could not be read, without a warning', async () => {
    show({ host: 'h', flightPort: 32010, quackPort: 9494, internalCA: false }, { status: 503 })
    await waitFor(() => expect(screen.getByText(/could not be read here/)).toBeTruthy())
    expect(screen.queryByRole('alert')).toBeNull()
  })
})
