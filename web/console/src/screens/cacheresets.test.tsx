import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { Api } from '../lib/api'
import type { Session } from '../lib/auth'
import { AppContext } from '../lib/context'
import { policyParts } from '../lib/policy'
import type { Config, Rights } from '../lib/types'
import { resetProblem } from './CacheResetDialog'
import { Sources } from './Policy'

// spec 025 part 2: each attached catalog's cache reset scripts on the Policy page's Sources - read by whoever the node
// lets read the view, a level edited by the policy bundle through a preview of the statement it writes (jsdom has no
// showModal: a <dialog>'s content is found with hidden: true)

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

const config = { platform: 'corp', audiences: { nodes: 'hugr-nodes' }, mounts: {}, links: [], scopes: [] } as unknown as Config
const policy: Rights = { fleet: false, sessions: false, endSession: false, drain: false, resume: false, tracing: false,
  scale: false, policy: true, infrastructure: false, events: false, drift: false, profile: false, effective: false, order: false,
  deployment: 'cluster', bundles: ['policy'], views: ['source_cache_resets'], functions: [] }

const read = (shown: boolean) => ({
  node: 'hugr-node-etl-a', group: 'etl', sources: [
    { database: 'etl_pg', type: 'postgres', attached: true, version: 'v1', levels: [
      { level: 'TABLE', sql: shown ? 'CALL postgres_clear_cache()' : '', shown, origin: 'set' },
      { level: 'SCHEMA', sql: '', shown, origin: 'default' },
      { level: 'SOURCE', sql: shown ? 'CALL postgres_clear_cache()' : '', shown, origin: 'default' },
    ] },
  ],
})

function mount(rights: Rights) {
  const api = new Api({ getToken: async () => 't' }, 'hugr-nodes')
  render(
    <AppContext.Provider value={{ config, session: {} as Session, api, rights }}>
      <MemoryRouter><Sources /></MemoryRouter>
    </AppContext.Provider>,
  )
}

describe("a catalog's cache reset scripts (spec 025 part 2)", () => {
  it('lists each level, and writes one as previewed', async () => {
    expect(policyParts.find((p) => p.path === 'sources')?.offered(policy)).toBe(true)
    const calls: { url: string; body?: Record<string, unknown> }[] = []
    vi.stubGlobal('fetch', vi.fn(async (url: string, init?: RequestInit) => {
      const body = init?.body ? JSON.parse(String(init.body)) : undefined
      calls.push({ url: String(url), body })
      if (String(url).includes('source-cache-reset/preview')) {
        return new Response(JSON.stringify({ statements: ["CALL platform.drop_source_cache_reset('etl_pg', 'TABLE')"], answers: [] }), { status: 200 })
      }
      if (String(url).endsWith('source-cache-reset')) {
        return new Response(JSON.stringify({ statements: body.statements, answers: [{ ok: true }] }), { status: 200 })
      }
      return new Response(JSON.stringify(read(true)), { status: 200 })
    }))
    mount(policy)
    await waitFor(() => expect(screen.getByText(/Read on hugr-node-etl-a of etl/)).toBeTruthy())
    expect(screen.getByText('nothing at this level')).toBeTruthy()
    expect(screen.getAllByText('CALL postgres_clear_cache()').length).toBe(2)
    fireEvent.click(screen.getByRole('button', { name: 'Edit the TABLE reset of etl_pg' }))
    fireEvent.click(screen.getByRole('button', { name: 'Back to the default', hidden: true }))
    await waitFor(() => expect(screen.getByText("CALL platform.drop_source_cache_reset('etl_pg', 'TABLE')")).toBeTruthy())
    const preview = calls.find((c) => c.url.includes('preview'))
    expect(preview?.body).toEqual({ form: { group: 'etl', database: 'etl_pg', level: 'TABLE', op: 'default', sql: 'CALL postgres_clear_cache()' }, version: 'v1' })
    fireEvent.click(screen.getByRole('button', { name: 'Write', hidden: true }))
    await waitFor(() => expect(calls.some((c) => c.url.endsWith('source-cache-reset'))).toBe(true))
    const write = calls.find((c) => c.url.endsWith('source-cache-reset'))
    expect(write?.body?.statements).toEqual(["CALL platform.drop_source_cache_reset('etl_pg', 'TABLE')"])
    expect(write?.body?.version).toBe('v1')
  })

  it('shows a reader no script and no edit, and offers nothing without the view', async () => {
    const reader = { ...policy, policy: false }
    vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify(read(false)), { status: 200 })))
    mount(reader)
    await waitFor(() => expect(screen.getAllByText('not shown').length).toBe(3))
    expect(screen.queryByRole('button', { name: /Edit the/ })).toBeNull()
    const none = { ...policy, views: [] }
    expect(policyParts.find((p) => p.path === 'sources')?.offered(none)).toBe(false)
  })

  it('takes an empty script, refuses a blank one', () => {
    expect(resetProblem('')).toBeUndefined()
    expect(resetProblem('  \n')).toBeTruthy()
    expect(resetProblem('CALL a()\n\tCALL b()')).toBeUndefined()
    expect(resetProblem('SELECT \u0001')).toBeTruthy()
  })
})
