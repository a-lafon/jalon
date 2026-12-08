import type { AgentInfo, On, SessionMeasureInput, SessionPromptCache, SessionUsage } from 'claude-code'
import { expect, mock, test } from 'claude-code/testing'

const hour = 3_600_000

// world stands for the engine beneath the plugin: the main conversation's usage,
// the agents it runs, the binary's answer to idle-compact, and the instructions
// of each compaction the plugin asks for: none, the summarizer's own. Each
// field can be changed while the test runs.
function world(on: On) {
  const w = {
    tokens: 250_000,
    cache: { isWarm: true, expiresAt: hour, ttl: '1h' } as SessionPromptCache | undefined,
    agents: [] as Pick<AgentInfo, 'id' | 'status'>[],
    answer: 'compact\n',
    runs: [] as { argv: readonly string[]; stdin?: string }[],
    compactions: [] as (string | undefined)[],
  }
  const clock = mock.clock(on, { now: 0 })
  on('session.surfaces', () => ({ value: ['terminal'] }))
  on('session.id', () => ({ value: 'b7c1e2d4-0000-4000-8000-000000000001' }))
  on('session.usage', () => ({
    value: { startedAt: 0, context: { tokens: w.tokens, window: 1_000_000 }, rateLimits: [], promptCache: w.cache } as SessionUsage,
  }))
  on('agent.list', () => ({ value: w.agents as AgentInfo[] }))
  on('session.measure', (_$, e) => ({ changed: e.changed }))
  on('process.run', (_$, e) => {
    w.runs.push({ argv: e.argv, stdin: e.init?.stdin })
    const stdout = e.argv[1] === 'idle-compact' ? w.answer : 'jalon ▰▰▰ 250K · reset advised\n'
    return { value: { exitCode: 0, stdout, stderr: '', isStdoutTruncated: false, isStderrTruncated: false } }
  })
  on('session.compact', (_$, e) => {
    w.compactions.push(e.instructions)
    return { messages: [{ role: 'user', text: 'The summary.', toolUses: [] }] }
  })
  return { w, clock }
}

type World = ReturnType<typeof world>['w']

// A request: the cache written again, which sets the plugin's timer.
async function request($: { session: { measure: (e: SessionMeasureInput) => Promise<unknown> } }, w: World) {
  await $.session.measure({ context: { tokens: w.tokens, window: 1_000_000 }, rateLimits: [], promptCache: w.cache, changed: ['promptCache'] })
}

const idleRuns = (w: World) => w.runs.filter(r => r.argv[1] === 'idle-compact')

test('compacts at 90% of the one-hour lifetime when the binary says so', async ($, on) => {
  const { w, clock } = world(on)
  await request($, w)

  await clock.advance(0.9 * hour - 1)
  expect(w.compactions).toEqual([])

  await clock.advance(1)
  expect(idleRuns(w).map(r => r.argv)).toEqual([['jalon', 'idle-compact', '--client', 'claude-code']])
  expect(JSON.parse(idleRuns(w)[0]?.stdin ?? '{}').context_window).toEqual({ total_input_tokens: 250_000 })
  expect(w.compactions).toEqual([undefined])
})

test('times a five-minute cache the same way', async ($, on) => {
  const { w, clock } = world(on)
  w.cache = { isWarm: true, expiresAt: 300_000, ttl: '5m' }
  await request($, w)

  await clock.advance(270_000)
  expect(w.compactions).toEqual([undefined])
})

test('leaves the conversation when the binary does not say compact', async ($, on) => {
  const { w, clock } = world(on)
  w.answer = ''
  await request($, w)

  await clock.advance(hour)
  expect(idleRuns(w).length).toBe(1)
  expect(w.compactions).toEqual([])
})

test('waits for the new expiry after a later request', async ($, on) => {
  const { w, clock } = world(on)
  await request($, w)

  // A request at 30 minutes moves the expiry to 90 minutes.
  await clock.advance(0.5 * hour)
  w.cache = { isWarm: true, expiresAt: 1.5 * hour, ttl: '1h' }
  await request($, w)

  await clock.advance(0.4 * hour)
  expect(w.compactions).toEqual([])
  await clock.advance(0.5 * hour)
  expect(w.compactions).toEqual([undefined])
})

test('does not compact while an agent it started is working', async ($, on) => {
  const { w, clock } = world(on)
  w.agents = [{ id: 'a1', status: 'running' }]
  await request($, w)

  await clock.advance(hour)
  expect(idleRuns(w)).toEqual([])
  expect(w.compactions).toEqual([])
})

test('does not compact a cache already gone cold', async ($, on) => {
  const { w, clock } = world(on)
  await request($, w)
  w.cache = { isWarm: false, expiresAt: hour, ttl: '1h' }

  await clock.advance(hour)
  expect(w.compactions).toEqual([])
})

test('sets no timer without a cache record', async ($, on) => {
  const { w, clock } = world(on)
  w.cache = undefined
  await request($, w)

  await clock.advance(2 * hour)
  expect(idleRuns(w)).toEqual([])
})

test('does not compact when the timer fires late, as after the machine slept', async ($, on) => {
  // The machine slept: the timer runs when the clock already reads two minutes past it.
  let slept = 0
  const drifting = ((name: string, handler: (...args: unknown[]) => { value: number }) =>
    name === 'clock.now'
      ? on(name, (...args: unknown[]) => ({ value: handler(...args).value + slept }))
      : (on as (n: string, h: unknown) => void)(name, handler)) as unknown as On
  const { w, clock } = world(drifting)
  await request($, w)

  slept = 120_000
  await clock.advance(0.9 * hour)
  expect(idleRuns(w)).toEqual([])
  expect(w.compactions).toEqual([])
})
