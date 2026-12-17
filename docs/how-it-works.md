# How it works

Jalon cannot reset a conversation itself, since editing history would break the prompt cache. So it tells you when, and the session's own model prepares how. There is no extra API call, and no conversation text leaves your machine.

## When it advises

The hooks read the context size from the conversation's transcript, and the **starting size** (the floor) from the conversation's first request, once. The floor is what a reset cannot remove: the system prompt, the tool definitions (MCP included), the agent and skill listings. A conversation that starts at 220K is not advised at its first prompt.

- `advise_tokens` is the growth above the floor at which the first advice comes (200K by default).
- `advise_step_tokens` is how much the context must grow after an advice before the next one (60K by default). It counts from the size at the last advice.
- After a compaction or a new session the context is much smaller, and the step starts again.

The moment to reset is often chosen rather than reached: a task just ended, a large log was read for nothing, the subject changed. `/jalon-advise` asks for the advice then, at any size, with the same instruction a threshold sends; it counts as an advice, so the next one comes one step above that size, and the [impact report](impact-report.md) does not count it as one Jalon gave.

`advise_tokens` is a judgment, not a measurement: the [replay test](cost-and-quality.md) backs resetting a large context, not that exact value. `advise_step_tokens` was set by replaying a fortnight of transcripts at each candidate value: 60K advises a second time the conversations that grew far past an advice they ignored, where 150K never advised them again. Check them against your own history with the [impact report](impact-report.md), and change them with `jalon init --advise-tokens` (see [configuration](configuration.md)).

The advice comes only on prompts you type, not on messages from other sessions, hand-backs from a subagent or background tasks, and only in a session a person typed in: a script or an agent that runs `claude -p` reads the model's last message as its output, so Jalon leaves the sessions it starts alone. It tells them apart from the transcript, where Claude Code marks a typed prompt; a session counts as typed in from the prompt after the first one you type. Known limit: a program that resumes a session you typed in, with `claude -p --resume`, is not detected, since the session stays recorded as typed in, so its prompts can get the prompt hook's advice; the stop hook checks the turn's own prompt and leaves such a turn alone. The hooks work in the terminal and in the VS Code extension, need no other process, never block your prompt, and give up after 500 ms.

Two hooks give the advice. The **prompt hook** runs before each prompt you type is sent, and adds the advice to the model's context. The **stop hook** runs when the model ends a turn you started, and acts in two cases:

- the context crossed the threshold during the turn: it gives the advice then, instead of at your next prompt, which can come many requests later;
- a hook advised during the turn, and no message of the turn gave the Jalon section nor the lines to copy for a written handoff: it reminds the model once, unless Claude Code compacted the conversation during the turn, so the advice shows even where the client shows no notice, as in the VS Code extension. After its own advice the model may go on to its work, or to a prompt you queued while it worked, and end the turn without the section: the reminder then comes at that second end of the turn.

In both cases it blocks the end of the turn once, twice at most when the reminder follows its own advice: the model goes on in the same turn, with one more request or more when it writes the handoff, and gives the section after the reply you already see, before any handoff file, so a prompt you type while the file is being written cannot carry the advice away with the turn; it is never asked to repeat its answer. A reply that already ends with a Jalon section, which some models repeat on their own after a first advice, is not blocked: the crossing is recorded, so the next advice comes one step later. The stop hook reads the size from the transcript, where Claude Code has not yet written the turn's last request when the hook runs: a crossing that only the last request shows is advised at your next prompt instead.

A replay of 54 real sessions of one week through the hooks of 0.1.0, which had only the prompt hook, and of the stop hook, with each transcript fed line by line and the turn's last request held back as Claude Code does: the stop hook advised 2 sessions that 0.1.0 never advised, since no prompt was typed after the crossing, and 2 others earlier, at 256K instead of 317K and at 259K instead of 297K. A turn that grows the context by itself still gets the advice only at its end: one that went from 72K to 365K was advised at 365K, against 372K at the next prompt with 0.1.0.

## What you see

At the first prompt past the threshold, the terminal shows a one-line notice, `Jalon: context at 212K tokens, a reset proposal follows the answer.` (the VS Code extension does not show it), and the model is asked to answer your message first, then end its reply with one recommendation, in the language you write in, in a quoted block that starts with **Jalon** so you can tell where it comes from, and only in that reply:

1. a **new session**, when the task has changed;
2. a **handoff**: the model writes a file in `.jalon/handoffs/` and gives you the lines to resume from it, which name no task (see [handoffs](handoffs.md));
3. a **`/compact` line** naming what to keep and what to drop.

While background work the model started that will report back (agents, background commands) is still running, the model is asked not to recommend a new session or `/clear`, but to give its section first, with a `/compact` line that keeps the running work and names the handoff's path, and the line to type once the work has reported, then to write that handoff now, while the whole conversation is in context. The line to type once the work has reported is `/jalon-handoff`, which updates that handoff with the work's results (or, without the command, a request to do so). A compaction keeps a summary written without knowing what comes next; the handoff written before it keeps the decisions, what was dropped and what was checked.

The section also says how long the prompt cache keeps the context, an hour or 5 minutes, as the conversation's last request wrote it to the cache. After a longer pause the next request writes the whole context to the cache again, which costs forty times reading it with the one-hour cache. So a reset is best taken before a pause. Once the cache has expired, a `/compact` still costs less than going on: it sends the context once as plain input, at half the write price, and what follows starts small (see [cost and quality](cost-and-quality.md#after-a-pause)).

The instruction also asks the handoff and the `/compact` line to give exact values word for word: full paths, line ranges, commits, IDs, error messages. In my tests, those are what a reset lost, not the state of the work ([cost and quality](cost-and-quality.md#what-later-recall-tests-showed)). When the last request wrote nothing to the cache, the line is left out.

The instruction also names the three largest tool results Jalon found: the tool, the file, command or pattern it acted on, and a size. A handful of results usually carry most of the context, one large file read, one verbose command, one MCP answer, and the model cannot see their sizes from inside the conversation; it is asked to use them and to say in one line what its `/compact` line or its handoff drops. Two bounds hold, and the instruction states both. The sizes are estimated from the text of the results, not measured token counts: no field of the transcript attributes tokens to one tool call, so a figure here is an order of magnitude, never something to report as a measurement. And the list covers the recent context, the part of the transcript the hook read, not the whole conversation: these are the largest Jalon could see, not the largest there are. When it finds none, or when the search reaches its own time budget, the advice comes without the list.

When the threshold is crossed during a turn, the section comes as a message of its own after the reply, and the terminal shows `Jalon: context at 296K tokens, a reset proposal follows.` The terminal also shows what the stop hook asked the model, labelled `Stop hook feedback`. The hook sends it as additional context, which Claude Code reads since 2.1.163 (checked with 2.1.306); an older Claude Code ignores it, and the section does not come.

You run the command; Jalon never does.

## Status line

`jalon init` adds it. It shows in the terminal only (the VS Code extension has none): a pole of three bands, then the size:

```
jalon ▱▱▱ 40K
jalon ▰▱▱ 95K
jalon ▰▰▱ 160K
jalon ▰▰▰ 230K · reset advised
```

A band fills at each third of `advise_tokens` of growth above the floor, so the pole is full, and `· reset advised` shown, by the hook's rule. It stays full after the first advice. The filled bands are red; set `NO_COLOR` to drop the color. With the advisor disabled, it shows the size alone: `jalon 230K`. It reads the floor from the state file the hook keeps for the session, and writes nothing; until the hook has kept the floor of a session, at the end of its first turn, the pole stays empty. It prints nothing when the size is unknown, and gives up after 200 ms.

`jalon init` sets it when you have none, and never replaces yours; `jalon init --statusline=false` leaves it out. To add it to an existing status line, pipe the same stdin to both commands in a small script and join their outputs:

```sh
#!/bin/sh
input=$(cat)
printf '%s  %s' "$(printf '%s' "$input" | ~/bin/my-status.sh)" "$(printf '%s' "$input" | jalon statusline --client claude-code)"
```

## The pole above the prompt

An alternative to the status line: a Claude Code mod, in `plugin/`, draws the same pole on a row of its own above the prompt, with `· reset advised` in red. It draws every band as `▰`, the filled ones red and the others dimmed, since Claude Desktop's font draws `▰` and `▱` at different sizes. It also shows in the Code tab of Claude Desktop; the VS Code chat panel does not draw mods, so it shows nothing there, and does not run the binary. Install it in place of the status line:

```
jalon init --mod
```

<img alt="The pole above the prompt in a Claude Code session, full, with reset advised in red" src="../assets/mod.png" width="640">

*A real Claude Code session, with `advise_tokens` lowered to 6K so the pole fills in a few prompts.*

The mod only draws. After each turn, and when a session starts or resumes, it runs `jalon statusline` with the context size Claude Code reports and draws its answer, so the rule stays the binary's and the mod writes nothing. It updates at the end of a turn, where the status line updates during it. It draws nothing when the binary is missing or fails, or when the advisor is disabled.

Prefer the status line unless you want the pole in Claude Desktop or on a row of its own:

- **Claude Code's mod API is early access** and may change between releases; a change can stop the mod from drawing until it is updated.
- **It needs Claude Code 2.1.292 or later**, and runs as code inside Claude Code, with your permissions; an organization can block mods it does not manage.
- **It does not update with Jalon.** Claude Code does not update mods from a marketplace like this one unless you turn auto-update on, in `/plugin`, Marketplaces. Otherwise run `claude plugin update jalon@jalon`.

`jalon init --uninstall` removes it with the rest; `jalon init --statusline` cannot be combined with `--mod`.

### Idle compaction

Off by default, and the one thing Jalon does rather than advises. With the mod installed and `context.idle_compact_tokens` set, a conversation left idle is compacted shortly before its prompt cache expires, so the prompt you type when you come back re-reads a summary instead of writing the whole context to the cache again.

At 90% of the cache lifetime after the conversation's last request (54 minutes with the one-hour cache, as Claude Code's own idle compaction), the mod runs `jalon idle-compact`, which answers `compact` when the context has grown by `idle_compact_tokens` above the conversation's starting size; the mod then runs the same compaction as `/compact`, with no instructions of its own. It does nothing when a request came since, when an agent the conversation started is still working, when the cache is already cold, or when the timer fired more than a minute late, as after the machine slept: a compaction then reads the whole context at full price. Each compaction Jalon asked for is a line in `~/.jalon/idle-compact.log`.

Why: Claude Code compacts idle conversations itself in Claude Desktop and VS Code, at 200K tokens and above, but in the terminal only where a server-side feature is on for your account. In one test in a real terminal session, a synthetic conversation at 111K tokens compacted 30 seconds before its cache expired, and the prompt typed after the expiry wrote 3.7K tokens to the cache instead of 111K. Over 35 days of my own sessions, the pauses past 54 minutes at 100K tokens and above were 119 returns after the cache expired, 7 returns before it, and 154 conversations never resumed, which such a timer would have compacted for nothing.

Its cost is what any compaction loses. On four of my conversations, a compaction kept about three quarters of the exact facts a later question asked for (paths, IDs, decisions), and giving the summarizer Jalon's instructions did not measurably change that, so the mod gives none. Set it, for instance at `idle_compact_tokens: 50000`, if you would rather lose some details than pay for the whole context after each long pause. A background command still running is not seen, only agents.

## Advice inside a subagent

Off by default. No hook advises a subagent otherwise: the advice goes to the conversation you type in, and a subagent given a whole task (implement a ticket, write a pull request, a long web search) can grow its own context far past the threshold before it hands back. Set `context.subagent_advice: true`, then run `jalon init`: it adds a third hook, `jalon hook subagent`, on Claude Code's `PostToolUse` event. Turned off again, the next `jalon init` removes it. While it is not installed, nothing runs on a tool call.

Claude Code runs that hook after every tool call, the main conversation's and each subagent's, and gives it the subagent's ID inside a subagent. Outside one the hook exits at once. Inside one it reads the end of the subagent's own transcript, as the prompt hook reads the conversation's, and counts the growth above the subagent's first request with the same `advise_tokens` and `advise_step_tokens`. At the crossing it adds a note to the subagent's model, next to the tool result: finish the step in progress, then end with the report to the agent that launched it, written like a handoff (what is done; what was checked, with the command or test and its result; what was not checked; what remains; pitfalls), so that the rest can go to a fresh subagent. It is not told to stop in the middle of a step, and nothing is said to the parent or to you. Each subagent gets the note once, and again after each further `advise_step_tokens`; a compaction inside the subagent starts the count again. Its state is a file per subagent next to the session's, removed after the same 7 days.

Checked with Claude Code 2.1.351, where the hook's input inside a subagent carries `agent_id` and the session's transcript path, and the subagent's transcript sits in `<session>/subagents/agent-<agent_id>.jsonl`. Claude Code writes that file with a lag: in a test, a request was not in it yet when the tool call after it ended some 50 ms later, and was after a 2-second tool call. The note can then come one tool call or more after the crossing. On one machine, the hook took 6 to 17 ms per call, against a 27 MB subagent transcript, and 5 to 14 ms on a tool call of the main conversation.

Not measured: whether a subagent that hands back early, plus the fresh one that takes over, costs less than one that goes on. The new subagent starts again at its own starting size and must find again what the report leaves out.

## What Jalon reads and writes

What Jalon reads from a transcript belongs to a format internal to Claude Code, not a published one: the usage of the last request, which gives the context size, the `compact_boundary` entry, which tells Jalon a compaction reset the conversation, and the `tool_use` and `tool_result` blocks the advice names the largest tool results from. Should that entry disappear in a later version, Jalon falls back to the size test, a size that fell under half the previous one. Any Claude Code version can change that format: the list of largest tool results then goes empty, and the advice comes without it.

Jalon writes only:

- **the advice**, added to the model's context:
  - by the prompt hook, on a prompt you typed, when the threshold is crossed;
  - by the stop hook, at the end of a turn you started, when the threshold was crossed during the turn or the reply left out the section asked for. It makes the model go on once to add the section, and once more to remind it when its own advice got neither the section nor the lines to copy;
  - only in a session you typed in, not one a program started with `claude -p`. A program that resumes a session you typed in is not detected by the prompt hook;
- **a note to keep the handoff up to date**, added by the prompt hook to the model's context on each prompt you type after the advice's handoff was written, until a compaction or the next advice;
- **`.jalon/handoffs/`** in your project, with its `.gitignore`; the model writes the handoff files when you take that option;
- **a note to a subagent** whose context grew past the threshold, added by the subagent hook to that subagent's context, only when [advice inside a subagent](#advice-inside-a-subagent) is on;
- **`~/.claude/settings.json`**, only when you run `jalon init`, with a `.jalon.bak` backup;
- **`~/.claude/skills/jalon-*/`**, when you run `jalon init` without `--skill=false`: the five `/jalon-*` skills, which only you invoke, so their descriptions are not added to the starting context (checked with Claude Code 2.1.296 for one, 2.1.302 for five); a later `jalon init` updates them, and never replaces a skill it did not write;
- **`~/.jalon/`**: its session state, its config when `jalon init` sets a threshold, and `idle-compact.log` when [idle compaction](#idle-compaction) is on.

The one exception is the mod, when you ask for it: `jalon init --mod` runs Claude Code's `claude plugin install`, which downloads the mod from GitHub and records it in `~/.claude/settings.json`, and `jalon init --uninstall` runs `claude plugin marketplace remove jalon`. The mod itself only runs `jalon statusline` and draws its answer.

## Other clients

Everything specific to Claude Code sits in `internal/client/claudecode`, behind the `client.Adapter` interface in `internal/client/client.go`: how to read the hook input, find the context size and the typed prompts, write the hook output, the reset commands, through the optional `client.Stopper` how to read a stop event and block the end of a turn, and through the optional `client.Installer` how to install the hooks. To add a client, implement that interface in `internal/client/<name>/`, register it in `cmd/jalon/clients.go`, and install `jalon hook prompt --client <name>` as that client's prompt hook, and `jalon hook stop --client <name>` as its stop hook when it has one.

The integration tests, in `cmd/jalon/e2e_test.go`, run the real client against a fake model API that reports chosen context sizes; another client can be tested the same way once it has an adapter, with a fake of the API it calls.
