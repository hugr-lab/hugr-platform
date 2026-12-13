import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { Api } from '../lib/api'
import type { Session } from '../lib/auth'
import { AppContext } from '../lib/context'
import { policyParts } from '../lib/policy'
import type { Config, Rights } from '../lib/types'
import { Sources } from './Policy'

// spec 025: a source's caches reset on every node, from the Policy page's Sources - the cluster bundle's, whether or not
// it reads what exposes a source

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

const config = { platform: 'corp', audiences: { nodes: 'hugr-nodes' }, mounts: {}, links: [], scopes: [] } as unknown as Config
const cluster: Rights = { fleet: true, sessions: false, endSession: false, drain: false, resume: false, tracing: false,
  scale: true, policy: false, infrastructure: true, events: false, drift: false, profile: true, effective: false, order: false,
  deployment: 'cluster', bundles: ['observe', 'operate', 'cluster'], views: [], functions: [] }

function mount(rights: Rights) {
  const api = new Api({ getToken: async () => 't' }, 'hugr-nodes')
  render(
    <AppContext.Provider value={{ config, session: {} as Session, api, rights }}>
      <MemoryRouter><Sources /></MemoryRouter>
    </AppContext.Provider>,
  )
}

describe("a source's refresh on every node (spec 025)", () => {
  it('is offered to the cluster bundle, and sends the source, schema and table', async () => {
    expect(policyParts.find((p) => p.path === 'sources')?.offered(cluster)).toBe(true)
    const calls: { url: string; body?: unknown }[] = []
    vi.stubGlobal('fetch', vi.fn(async (url: string, init?: RequestInit) => {
      calls.push({ url: String(url), body: init?.body ? JSON.parse(String(init.body)) : undefined })
      return new Response(JSON.stringify({ node: 'hugr-node-etl-a', database: 'sales', schema: 'public', table: 'orders' }),
        { status: 200 })
    }))
    mount(cluster)
    const button = screen.getByRole('button', { name: 'Refresh on every node' }) as HTMLButtonElement
    expect(button.disabled).toBe(true)
    fireEvent.change(screen.getByLabelText('Source'), { target: { value: 'sales' } })
    fireEvent.change(screen.getByLabelText('Table (optional)'), { target: { value: 'orders' } })
    expect(button.disabled).toBe(true) // a table without its schema
    expect(screen.getByText("Name the table's schema too.")).toBeTruthy()
    fireEvent.change(screen.getByLabelText('Schema (optional)'), { target: { value: 'public' } })
    fireEvent.click(button)
    await waitFor(() => expect(screen.getByRole('status').textContent).toMatch(/Every node resets sales\.public\.orders/))
    // the source list is the exposures reader's: not read without it
    expect(calls.map((c) => c.url)).toEqual([expect.stringMatching(/policy\/sources\/sales\/refresh$/)])
    expect(calls[0].body).toEqual({ schema: 'public', table: 'orders' })
  })

  it('is not offered without the cluster bundle', () => {
    const reader = { ...cluster, infrastructure: false, functions: ['exposures'] }
    vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify({ sources: ['sales'] }), { status: 200 })))
    mount(reader)
    expect(screen.queryByRole('button', { name: 'Refresh on every node' })).toBeNull()
  })
})
