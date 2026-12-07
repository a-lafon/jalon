import type { EngineInterface, Register } from 'claude-code'

// The pole as `jalon statusline` draws it: the binary keeps the rule (the
// session's starting size, advise_tokens), the mod only draws its answer.
type Pole = { filled: number; size: string; isAdvised: boolean }

const poleLength = 3
const poleRed = '#E8381B'

let binary = 'jalon'
let pole: Pole | null = null

// The idle compaction, off unless context.idle_compact_tokens is set: at 90% of
// the prompt cache's lifetime after the main conversation's last request, as
// Claude Code's own idle compaction, the binary is asked whether to compact, so
// a return after the cache expired re-reads a summary instead of everything.
const idleShare = 0.9
// A timer this late fired after the machine slept: the cache may be gone, and a
// compaction would then read the whole context at full price.
const idleLateMs = 60_000
const busyStatuses = ['pending', 'running', 'waiting']
let idleTimer: { cancel(): void } | undefined

export const register: Register = (on, options) => {
  binary = typeof options.binary === 'string' && options.binary !== '' ? options.binary : 'jalon'

  // A resumed session, or a reload, has a size before its next turn.
  on('session.start', async ($, e, next) => {
    const result = await next(e)
    await measure($, (await $.session.usage()).context.tokens)
    await armIdle($)
    return result
  })

  on('session.measure', async ($, e, next) => {
    if (e.changed.includes('context')) {
      await measure($, e.context.tokens)
    }
    if (e.changed.includes('promptCache')) {
      await armIdle($)
    }
    return next(e)
  })

  on('ui.render', { component: 'AbovePrompt' }, async ($, e, next) => {
    if (pole === null || e.props.hasSurvey) {
      return next(e)
    }
    const { Box, Text } = $.ui.resolve(e)
    // One glyph for every band, only its color says it is filled: Claude
    // Desktop's font draws ▰ and ▱ at different sizes.
    return (
      <Box>
        <Text dimColor>jalon </Text>
        <Text color={poleRed}>{'▰'.repeat(pole.filled)}</Text>
        <Text dimColor>{'▰'.repeat(poleLength - pole.filled)}</Text>
        <Text dimColor> {pole.size}</Text>
        {pole.isAdvised ? <Text color={poleRed}> · reset advised</Text> : null}
      </Box>
    )
  })
}

// measure asks the binary for the pole at this size, with the input its status
// line reads, and redraws. The pole is cleared when there is no size, when the
// binary is missing or fails, and when the advice is off (no pole printed). The
// binary is not run when nothing draws the band, as in the VS Code chat panel.
async function measure($: EngineInterface, tokens: number | undefined) {
  pole = null
  const isDrawn = (await $.session.surfaces()).some(s => s === 'terminal' || s === 'desktop')
  if (isDrawn && tokens !== undefined && tokens > 0) {
    const input = JSON.stringify({
      session_id: await $.session.id(),
      context_window: { total_input_tokens: tokens },
    })
    try {
      const { exitCode, stdout } = await $.process.run([binary, 'statusline', '--client', 'claude-code'], {
        stdin: input,
        env: { NO_COLOR: '1' },
        timeoutMs: 2000,
      })
      if (exitCode === 0) {
        pole = parsePole(stdout)
      }
    } catch {
      // The binary is missing or hung: draw nothing, as the status line does.
    }
  }
  $.ui.invalidate('ui.render')
}

// armIdle sets the idle timer from the main conversation's prompt cache, in
// place of the one set before; no timer while the cache is cold or unknown.
async function armIdle($: EngineInterface) {
  idleTimer?.cancel()
  idleTimer = undefined
  try {
    const cache = (await $.session.usage()).promptCache
    if (cache?.expiresAt === undefined || !cache.isWarm) {
      return
    }
    const { expiresAt } = cache
    const fireAt = expiresAt - (cache.ttl === '1h' ? 3_600_000 : 300_000) * (1 - idleShare)
    idleTimer = $.clock.after(Math.max(0, fireAt - (await $.clock.now())), () => {
      void idle($, expiresAt, fireAt)
    })
  } catch {
    // An older Claude Code without the cache record or the timer: no idle compaction.
  }
}

// idle compacts when the conversation is still idle with its cache warm, no
// agent it started is still working, and the binary says the context grew enough.
async function idle($: EngineInterface, expiresAt: number, fireAt: number) {
  try {
    const usage = await $.session.usage()
    // A request since the timer was set moved the expiry: set it again from there.
    if (usage.promptCache?.expiresAt !== expiresAt) {
      await armIdle($)
      return
    }
    if (!usage.promptCache.isWarm || (await $.clock.now()) - fireAt > idleLateMs) {
      return
    }
    // The result of running work would reach a conversation that lost why it started.
    if ((await $.agent.list()).some(a => busyStatuses.includes(a.status))) {
      return
    }
    const tokens = usage.context.tokens
    if (tokens === undefined || tokens <= 0) {
      return
    }
    const input = JSON.stringify({ session_id: await $.session.id(), context_window: { total_input_tokens: tokens } })
    const { exitCode, stdout } = await $.process.run([binary, 'idle-compact', '--client', 'claude-code'], {
      stdin: input,
      timeoutMs: 2000,
    })
    if (exitCode === 0 && stdout.trim() === 'compact') {
      await $.session.compact()
    }
  } catch {
    // A turn started meanwhile, the binary is missing, or the compaction was refused: leave the conversation as it is.
  }
}

// parsePole reads `jalon ▰▰▱ 230K · reset advised` without color.
export function parsePole(line: string): Pole | null {
  const match = /^jalon ([▰▱]{3}) (\d+K)( · reset advised)?$/.exec(line.trim())
  if (match === null) {
    return null
  }
  const [, bands = '', size = '', advice] = match
  return { filled: [...bands].filter(c => c === '▰').length, size, isAdvised: advice !== undefined }
}
