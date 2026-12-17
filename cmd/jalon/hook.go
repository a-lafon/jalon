package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/a-lafon/jalon/internal/advisor"
	"github.com/a-lafon/jalon/internal/cli"
	"github.com/a-lafon/jalon/internal/client"
	"github.com/a-lafon/jalon/internal/config"
	"github.com/a-lafon/jalon/internal/handoff"
	"github.com/a-lafon/jalon/internal/transcript"
)

// hookTimeout bounds the whole command: the hook runs before every prompt is
// sent and must never delay it noticeably. Tests lift it, so a slow runner
// never loses the output.
var hookTimeout = 500 * time.Millisecond

// The instruction is what the session's model is asked to do when a reset is
// advised: an opening, which says when to give the section, then the body,
// which describes it. The body is the same for both hooks and every client, so
// the advice cannot drift between them. {tokens} is filled in the openings;
// {dir} (the absolute handoff folder), {name} (the handoff file name prefix)
// and {header} (the handoff's first lines) in the body, and so are the
// client's commands: {clear}, {compact}, {resume}, the line that resumes
// from the handoff (see resumeLine), {update} (see updateLine) and
// {outputs} (see outputsList).
const (
	promptOpening = `Jalon: this conversation holds about {tokens}K tokens of context. Answer the user's message first.
Then give, before any file you write, `
	stopOpening = advisor.MessagePrefix + `{tokens}K tokens. Your answer to the user is done and shown: do not repeat it.
Give, as your next message and before any file you write, `
	instructionBody = `a short section written as a Markdown blockquote (every line starts with "> "), whose first words are
**Jalon** —, in the language the user writes in; it recommends ONE option:
1. New session: the latest request starts a task unrelated to the earlier work. Say so in one line.
2. Handoff: the same task continues and much state must carry over. Give the section first, then write
   {dir}/{name}-<short-slug>.md, in the language the user writes in. {header} Then: goal, decisions and why, what was dropped and why, with every item the handoff it follows left open and this one does not carry, one line each: done, abandoned or moot, and why, current state (when the work sits in a repository, the branch, worktree and base commit read from it now, never copied from the handoff it follows; what was checked, with the
   command or test run and its result in a few words; what was not: ideas, assumptions, untested fixes), the user's latest request and the answer this reply gives it, files involved, a path outside the project, a scratchpad, a container or a port given with the fact it establishes and how to obtain it again, since none of them may still exist, next steps (proposals to confirm with the user, not orders), pitfalls and what not to redo, each naming the branch, commit or directory it was verified on; one inherited from the handoff it follows is repeated only after checking it still holds for the work as it stands, else say what changed.
   Never list an outward action (push, release tag, pull or merge request, API call, message to a person or another session) as a thing
   to do: at most as waiting for the user's OK, repeating there the constraints on what it may say. State the facts the next steps need from outside sources
   (tickets, docs, web pages, logs): a new session cannot see them. No raw tool output. Then give the user the lines to copy, in a code block: {clear}, then {resume}
   If a skill or command you were given defines your role for the ongoing work, whether it was invoked at the start
   or later, say so in the handoff and list any background task to restart; then the second line is that command
   followed by the handoff's full path as plain text and ` + resumeRequest + `. Do not re-invoke a skill
   used once for a side task.
3. Compact: the same task continues with little state to carry. Give one ready line, in a code block: {compact} <what to keep;
   what to drop>.
In the handoff and in the compact line, give exact values word for word (full paths, line ranges, commits, IDs, error
messages): a reset loses them first, and the next session cannot find them again.
While background work you started that will report back (agents, background commands) is still running, do not recommend
a new session or {clear}: its result would reach a conversation that lost why it was started, or end with this session.
The section then recommends a compact whose line keeps the running work, what to do with its result, and option 2's
handoff full path as the record to update when the work reports, and gives, in a code block, the line the user
copies once the work has reported: {update}. After the section, write that handoff now, while the whole conversation
is in context, with the running work and what to do with its result in its current state.
{cache}{outputs}Keep the section under 10 lines, apart from the handoff file. Give it in this reply only: do not repeat it in later replies.
Write the section as text before any tool call that prepares or writes the handoff: lines to copy given alone after the file do not replace it.`
)

// cacheLine fills {cache} when the cache lifetime is known: after a longer
// pause the first request writes the whole context to the cache again, which
// costs many times reading it, and the same for a reset taken then.
const cacheLine = `Add one line to the section: the prompt cache keeps this context for {ttl}; after a longer pause, the next request
writes it all again, so the option is best taken before such a pause.
`

// cacheLifetime says d in words: "an hour", "5 minutes".
func cacheLifetime(d time.Duration) string {
	switch {
	case d == time.Hour:
		return "an hour"
	case d%time.Hour == 0:
		return fmt.Sprintf("%d hours", int(d.Hours()))
	default:
		return fmt.Sprintf("%d minutes", int(d.Minutes()))
	}
}

// outputsLine fills {outputs} when the tail found the largest tool results of
// what it read. They are the only figures the model has for what the context
// holds, so the wording bounds them twice: they cover the part Jalon read, not
// the conversation, and their sizes come from the text of the results, not
// from any token count. {list} is one line per result.
const outputsLine = `These are the largest tool results in the part of the conversation Jalon could read, their sizes estimated from
their text and not measured tokens; say in one line, in the section, which of them the option you recommend drops:
{list}`

// outputsList is outputsLine with one line per result, largest first, or ""
// when the tail found none: the advice is then unchanged. A result is given
// neither tool nor target when the read did not reach the call it answers,
// because the call is outside what was read, or past a compaction, or because
// the collection stopped at its deadline before it.
func outputsList(outputs []transcript.Output) string {
	if len(outputs) == 0 {
		return ""
	}
	list := ""
	for _, o := range outputs {
		what := strings.TrimSpace(o.Tool + " " + o.Target)
		if what == "" {
			what = "a result Jalon could not name"
		}
		list += "- " + what + ", about " + outputSize(o.Bytes) + "\n"
	}
	return strings.ReplaceAll(outputsLine, "{list}", list)
}

// outputSize says n bytes in round terms: the figure is an estimate from the
// result's text and is given as one.
func outputSize(n int) string {
	if n < 1024 {
		return strconv.Itoa(n) + " bytes"
	}
	return strconv.Itoa(n/1024) + " KB"
}

// resumeRequest is what follows the handoff's path on the resume line. A new
// session told only to resume checks again the state the handoff gives and
// starts on its next step, which costs requests the handoff was written to save.
const resumeRequest = `a request, in the user's language,
   to read it, sum up its goal, state and next step in three lines, keeping what was not checked marked as not
   checked, then wait for the user's request without checking again the state it describes; the request names no task
   or next step`

// updateLine is the line the user copies once background work has reported:
// the client's handoff command, which updates the session's handoff, else a
// request that does the same.
func updateLine(cmds client.Commands) string {
	if cmds.Handoff != "" {
		return cmds.Handoff + ", alone"
	}
	return "a request, in the user's language, to update that handoff with what changed and give the lines to resume from it"
}

// resumeLine is the line that resumes from the handoff: the client's resume
// command with the path when it has one, which does what resumeRequest asks,
// else the path attached and resumeRequest.
func resumeLine(cmds client.Commands) string {
	if cmds.Resume != "" {
		return cmds.Resume + " {dir}/{name}-<short-slug>.md (the full path), with nothing after it."
	}
	return cmds.Include + "{dir}/{name}-<short-slug>.md (the full path) followed by " + resumeRequest + "."
}

// handoffOpening answers the client's handoff command: the advice's body,
// with the handoff the user asked for in place of the option the size would
// choose. {focus} is the user's words after the command, when there are any;
// {update} names the session's handoff when it is already written.
const handoffOpening = `Jalon: the user typed {command} to ask for a handoff of this conversation now.{focus}{update}
Recommend option 2, the handoff, whatever the context size, and add one line with option 3's ready compact line, in case
the user prefers compacting. Give, before any file you write, `

// handoffAskedPrefix starts the message the user sees for the handoff command.
// It is not advisor.MessagePrefix, so the context report does not count it as
// an advice.
const handoffAskedPrefix = "Jalon: handoff asked"

// adviseOpening answers the client's advise command: the advice's own body, at
// a size that did not trigger it, with the choice of option left to the model.
const adviseOpening = `Jalon: the user typed {command} to ask for the reset advice of this conversation now; its context size did not
trigger one. Recommend exactly one of the three options below, the one this conversation calls for; prefer none of them.
Answer the user's message first.
Then give, before any file you write, `

// adviseAskedPrefix starts the message the user sees for the advise command.
// It is not advisor.MessagePrefix, so the context report does not count it as
// an advice: Jalon did not decide to give it.
const adviseAskedPrefix = "Jalon: advice asked"

// reminderPrefix starts the stop hook's reason when the reply lacks the section
// the advice of the turn asked for.
const reminderPrefix = advisor.ReminderPrefix

const hookUsage = `usage: jalon hook prompt|stop|subagent [-client name] [-config path]`

// runHook runs "jalon hook <name>": the prompt hook or the stop hook.
func runHook(ctx context.Context, args []string, stdin io.Reader, out io.Writer) error {
	if len(args) > 0 {
		switch args[0] {
		case "prompt":
			return runPromptHook(ctx, args[1:], stdin, out, time.Now())
		case "stop":
			return runStopHook(ctx, args[1:], stdin, out, time.Now())
		case "subagent":
			return runSubagentHook(ctx, args[1:], stdin, out, time.Now())
		}
	}
	return errors.New(hookUsage)
}

// stateMaxAge is how long a session's state file is kept after its last record.
const stateMaxAge = 7 * 24 * time.Hour

// runPromptHook works as a client's prompt hook (Claude Code's UserPromptSubmit
// by default). It outputs
// nothing, and exits 0, unless a reset is advised, and it never fails the
// prompt: any error just means no advice this time. It reads the context size
// from the transcript, so it needs no status line.
// loadConfig loads the config and names on stderr why it did not load: the
// loader rejects a key it does not know, and a hook that then silently does
// nothing looks like a Jalon that is not installed rather than a typo.
func loadConfig(flags *flag.FlagSet, path string) (config.Config, bool) {
	cfg, err := cli.LoadConfig(flags, path)
	if err != nil {
		fmt.Fprintln(stderr, "jalon:", err)
		return cfg, false
	}
	return cfg, true
}

func runPromptHook(ctx context.Context, args []string, stdin io.Reader, out io.Writer, now time.Time) error {
	flags := flag.NewFlagSet("hook prompt", flag.ContinueOnError)
	configPath := flags.String("config", config.DefaultPath(), "path to the config file")
	clientName := flags.String("client", defaultClient, "coding agent that runs the hook")
	if err := flags.Parse(args); err != nil {
		return err
	}
	adapter, err := clientFor(*clientName)
	if err != nil {
		fmt.Fprintln(stderr, "jalon:", err)
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(stdin, 4<<20))
	if err != nil {
		return nil
	}
	prompt, err := adapter.ReadPrompt(raw)
	// A prompt a person did not write, such as a message from another session,
	// gets no advice and leaves no trace: the advice waits for the next message.
	if err != nil || !prompt.Human || !advisor.SafeSessionID(prompt.Session) {
		return nil
	}

	b := bounded(ctx, hookTimeout, func() []byte {
		dir, err := sessionsDir()
		if err != nil {
			return nil
		}
		cfg, ok := loadConfig(flags, *configPath)
		if !ok || !cfg.Context.Enabled {
			return nil
		}
		advisor.Sweep(dir, now, stateMaxAge)

		// A resume shows as the handoff's path in the prompt: the advice's own
		// resume line holds it. Only the session's first prompt written by a
		// person is read, when the hook holds no state for it yet: a later path
		// is a mention, not a resume.
		prev, seen := advisor.Load(dir, prompt.Session)
		if prompt.Dir != "" && !seen {
			if name := resumedHandoff(prompt.Text, projectRoot(prompt.Dir)); name != "" {
				_ = advisor.SetHandoff(dir, prompt.Session, name, threadOf(name), "")
			}
		}
		// A compaction is looked for back to the prompt last recorded: what came
		// before it was already measured, and the work since may have regrown the
		// context past the size test.
		tail := adapter.ReadTail(prompt, "", false, false, prev.Prompt)
		if words, ok := handoffAsked(prompt.Text, adapter); ok {
			return askHandoff(dir, adapter, prompt, tail, cfg, words, now)
		}
		if _, ok := adviseAsked(prompt.Text, adapter); ok {
			return askAdvise(dir, adapter, prompt, tail, cfg, now)
		}
		st, ok := measure(dir, adapter, prompt, tail, cfg, now)
		if !ok {
			return writeBack(adapter, prompt, st)
		}
		// Only a session a person typed in is advised: in one a program drives, the
		// reply is the program's output. A program that resumes a session a person
		// typed in is not told apart. The prompt is not in the transcript yet, so any
		// typed prompt before it shows the session is typed in; it is looked for
		// only now, since in a program's session the search reads 8 MB. That read
		// is the advice path's own: it also brings the largest tool results.
		advice := adapter.ReadTail(prompt, "", true, true, "")
		if !st.Typed {
			if !advice.Typed ||
				advisor.Record(dir, prompt.Session, st.Size, now, prompt.ID, true, tail.Compacted) != nil {
				return nil
			}
		}
		body, ok := recordAdvice(dir, adapter, prompt, st, tail.CacheTTL, advice.Outputs, now, false)
		if !ok {
			return nil
		}
		kTokens := cli.TokensK(float64(st.Size))
		reply, err := adapter.Reply(
			advisor.MessagePrefix+kTokens+" tokens, a reset proposal follows the answer.",
			strings.ReplaceAll(promptOpening, "{tokens}", strings.TrimSuffix(kTokens, "K"))+body)
		if err != nil {
			return nil
		}
		return reply
	})
	_, _ = out.Write(b)
	return nil
}

// runStopHook works as a client's stop hook (Claude Code's Stop), run when the
// model ends a turn that a person's prompt started. It blocks the end of the
// turn once, so the model adds the section, when the reply lacks the section
// an advice of the turn asked for, or when the context crossed the threshold
// during the turn; after its own advice it may block once more, to remind.
// Like the prompt hook, it never fails the turn.
func runStopHook(ctx context.Context, args []string, stdin io.Reader, out io.Writer, now time.Time) error {
	flags := flag.NewFlagSet("hook stop", flag.ContinueOnError)
	configPath := flags.String("config", config.DefaultPath(), "path to the config file")
	clientName := flags.String("client", defaultClient, "coding agent that runs the hook")
	if err := flags.Parse(args); err != nil {
		return err
	}
	adapter, err := clientFor(*clientName)
	if err != nil {
		fmt.Fprintln(stderr, "jalon:", err)
		return nil
	}
	stopper, ok := adapter.(client.Stopper)
	if !ok {
		fmt.Fprintf(stderr, "jalon: %s has no stop hook\n", *clientName)
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(stdin, 4<<20))
	if err != nil {
		return nil
	}
	ev, err := stopper.ReadStop(raw)
	if err != nil || ev.ID == "" || !advisor.SafeSessionID(ev.Session) {
		return nil
	}

	b := bounded(ctx, hookTimeout, func() []byte {
		dir, err := sessionsDir()
		if err != nil {
			return nil
		}
		// Only a turn the prompt hook saw start from a person's prompt, not one a
		// notice or another session started, or the turn the last advice was given
		// at: a prompt queued while the model works runs the prompt hook within
		// that turn.
		st, ok := advisor.Load(dir, ev.Session)
		if !ok || st.Prompt != ev.ID && st.AdvisedPrompt != ev.ID {
			return nil
		}
		cfg, loaded := loadConfig(flags, *configPath)
		if !loaded || !cfg.Context.Enabled {
			return nil
		}

		if st.AdvisedPrompt == ev.ID {
			// The cheap case: the turn's last message holds the section, or the turn
			// was already reminded.
			if advisor.HasSection(ev.LastMessage) || st.RemindedPrompt == ev.ID {
				return nil
			}
			handoffDir := handoffFolder(ev.Dir)
			written := ""
			if st.Proposed != "" {
				written = lastHandoff(handoffDir, st.Proposed+"-")
			}
			// The handoff is written and the last message gives its path, in the
			// lines to copy, without the blockquote: a reminder would only make the
			// model give those lines a second time.
			if written != "" && strings.Contains(ev.LastMessage, filepath.Join(handoffDir, written)) {
				return nil
			}
			// After a compaction during the turn, the advice is moot: the boundary
			// shows it even when the work since has regrown the context past the
			// size test.
			// Bounded at the turn's own prompt: a queued prompt moved st.Prompt on.
			if t := adapter.ReadTail(ev.Prompt, "", false, false, ev.ID); t.Compacted || advisor.Compacted(st.LastAdvised, t.Size) {
				return nil
			}
			// The handoff file is written after the section, so the turn need not
			// end with it: reminding then would show the user a second section.
			// One read for both, in place of the typed one the block needs anyway.
			// The model is reminded once per turn: after the stop hook's own
			// advice, which blocked the turn, it may go on to its work or a queued
			// prompt and end with neither the section nor the lines; a turn whose
			// record shows no advice is never reminded after a block.
			turn := adapter.ReadTail(ev.Prompt, ev.ID, true, false, "")
			if turn.Section || !turn.Typed || turn.Reminded || ev.Blocked && !turn.Advised {
				return nil
			}
			reason := reminderPrefix + ", context at " + cli.TokensK(float64(st.LastAdvised)) +
				" tokens: no message of this turn gave the section the advice asked for. Do not repeat your answer.\n"
			if written != "" {
				reason += "The handoff " + filepath.Join(handoffDir, written) + " is already written: do not write another file, give the section with its lines to copy for it.\n"
			}
			// One sentence, not the body: the model got the body at the start of the
			// turn, and Claude Code's terminal prints the whole reason.
			reason += "Add now, before any file you write, that section: a Markdown blockquote starting with " + advisor.SectionMark + " — that recommends ONE option, a new session, a handoff written to " +
				filepath.Join(handoffDir, st.Proposed) + "-<short-slug>.md with the lines to copy, or a " + adapter.Commands().Compact + " line. Give it as text, before any tool call that prepares or writes the handoff."
			reply, err := stopper.StopReply(reason, "")
			// A reminder the state cannot record is not sent: the state is what
			// bounds it to one per turn.
			if err != nil || advisor.MarkReminded(dir, ev.Session, ev.ID) != nil {
				return nil
			}
			return reply
		}

		// Blocking once is enough: a model that ignores the reason costs one more
		// request, never a loop.
		if ev.Blocked {
			return nil
		}
		tail := adapter.ReadTail(ev.Prompt, "", false, false, st.Prompt)
		st, ok = measure(dir, adapter, ev.Prompt, tail, cfg, now)
		if !ok {
			return nil
		}
		// A program that runs claude -p reads the last message as its output: a
		// block would replace it. Only a turn whose prompt a person typed is
		// blocked; that is looked for only before blocking, since in a program's
		// session the search reads 8 MB. That read is the advice path's own: it
		// also brings the largest tool results.
		advice := adapter.ReadTail(ev.Prompt, ev.ID, true, true, "")
		if !advice.Typed {
			return nil
		}
		// A model may end its reply with a section of its own, as the advice of an
		// earlier turn asked: that reply already proposes a reset, so the advice
		// is recorded, and a block would only make it give a second section.
		if advisor.HasSection(ev.LastMessage) {
			_ = advisor.MarkAdvised(dir, ev.Session, st.Size, now, ev.ID, adviceVersion())
			return nil
		}
		body, ok := recordAdvice(dir, adapter, ev.Prompt, st, tail.CacheTTL, advice.Outputs, now, false)
		if !ok {
			return nil
		}
		kTokens := cli.TokensK(float64(st.Size))
		reply, err := stopper.StopReply(
			strings.ReplaceAll(stopOpening, "{tokens}", strings.TrimSuffix(kTokens, "K"))+body,
			advisor.MessagePrefix+kTokens+" tokens, a reset proposal follows.")
		if err != nil {
			return nil
		}
		return reply
	})
	_, _ = out.Write(b)
	return nil
}

// subagentAdvice is what a subagent's model is told when its context has grown
// by the threshold above its first request. It finishes its step, then hands
// back a report the parent can give a fresh subagent; nothing is said of
// stopping mid-step, nor of any outward action.
const subagentAdvice = `Jalon: this subagent's context holds about {tokens}K tokens, {grown}K above its first request. Do not stop in
the middle of a step: finish the one in progress. Then end your work with your final report to the agent that launched
you, written as a handoff, so that it can give what remains to a fresh subagent: what is done; what was checked, with
the command or test run and its result in a few words; what was not checked; what remains to do; pitfalls and what not
to redo. Give exact values word for word (full paths, commits, IDs, error messages). Say in one line of the report that
it ends there because this context grew.`

// runSubagentHook works as a client's hook on a subagent's tool calls (Claude
// Code's PostToolUse), which jalon init installs only when
// context.subagent_advice is on. Once the subagent's context has grown by
// advise_tokens above its own first request, it tells the subagent's model
// once to finish its step and hand back a report, and again after each further
// advise_step_tokens, as the advisor counts a conversation. It runs on every
// tool call, the main conversation's too, so it outputs nothing and reads no
// transcript outside a subagent, and reads only the end of the subagent's.
// Like the other hooks, it never fails the tool call.
func runSubagentHook(ctx context.Context, args []string, stdin io.Reader, out io.Writer, now time.Time) error {
	flags := flag.NewFlagSet("hook subagent", flag.ContinueOnError)
	configPath := flags.String("config", config.DefaultPath(), "path to the config file")
	clientName := flags.String("client", defaultClient, "coding agent that runs the hook")
	if err := flags.Parse(args); err != nil {
		return err
	}
	adapter, err := clientFor(*clientName)
	if err != nil {
		fmt.Fprintln(stderr, "jalon:", err)
		return nil
	}
	sub, ok := adapter.(client.SubagentAdvisor)
	if !ok {
		fmt.Fprintf(stderr, "jalon: %s has no subagent hook\n", *clientName)
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(stdin, 4<<20))
	if err != nil {
		return nil
	}
	ev, ok := sub.ReadSubagent(raw)
	if !ok || !advisor.SafeSessionID(ev.Session) {
		return nil
	}

	b := bounded(ctx, hookTimeout, func() []byte {
		dir, err := sessionsDir()
		if err != nil {
			return nil
		}
		cfg, loaded := loadConfig(flags, *configPath)
		if !loaded || !cfg.Context.Enabled || !cfg.Context.SubagentAdvice {
			return nil
		}
		size := sub.SubagentTail(ev).Size
		if size <= 0 {
			return nil
		}
		// A compaction inside the subagent shows as a size under half the last
		// one, which Record takes for one: the advice can then come again.
		id := advisor.SubagentID(ev.Session, ev.Agent)
		if advisor.Record(dir, id, size, now, "", false, false) != nil {
			return nil
		}
		st, ok := advisor.Load(dir, id)
		if !ok {
			return nil
		}
		if st.Floor == 0 {
			if floor, ok := sub.SubagentFloor(ev); ok && advisor.SetFloor(dir, id, floor) == nil {
				st.Floor = floor
			}
		}
		advice, _ := advisor.Advise(advisor.State{LastAdvised: st.LastAdvised}, st.Size, st.Floor,
			advisor.Config{AdviseTokens: cfg.Context.AdviseTokens, StepTokens: cfg.Context.AdviseStepTokens})
		// Recorded before it is shown, so the next tool call does not repeat it.
		if advice.Kind != advisor.Reset || advisor.MarkAdvised(dir, id, st.Size, now, "", adviceVersion()) != nil {
			return nil
		}
		reply, err := sub.SubagentReply(strings.NewReplacer(
			"{tokens}", strings.TrimSuffix(cli.TokensK(float64(st.Size)), "K"),
			"{grown}", strings.TrimSuffix(cli.TokensK(float64(st.Size-st.Floor)), "K"),
		).Replace(subagentAdvice))
		if err != nil {
			return nil
		}
		return reply
	})
	_, _ = out.Write(b)
	return nil
}

// handoffAsked tells whether text is the client's handoff command, alone or
// followed by a space, and returns the words after it.
func handoffAsked(text string, adapter client.Adapter) (string, bool) {
	return commandAsked(text, adapter.Commands().Handoff)
}

// adviseAsked tells whether text is the client's advise command, alone or
// followed by a space, and returns the words after it.
func adviseAsked(text string, adapter client.Adapter) (string, bool) {
	return commandAsked(text, adapter.Commands().Advise)
}

// commandAsked tells whether text is the command cmd, alone or followed by a
// space, and returns the words after it.
func commandAsked(text, cmd string) (string, bool) {
	text = strings.TrimSpace(text)
	// Only a command reads the client's skill files, not every prompt.
	if !strings.HasPrefix(text, "/") {
		return "", false
	}
	rest, ok := strings.CutPrefix(text, cmd)
	if cmd == "" || !ok || rest != "" && !unicode.IsSpace(rune(rest[0])) {
		return "", false
	}
	return strings.TrimSpace(rest), true
}

// askHandoff answers the handoff command at any size: it records the size as
// for any prompt, then names the handoff and records it as an advice does, so
// its thread, the stop hook's reminder and the write-back note work as for an
// advice, and the next advice comes one step later. When the session already
// wrote its proposed handoff, as before a compaction while background work ran,
// it keeps that name and asks to update the file in place.
func askHandoff(dir string, adapter client.Adapter, p client.Prompt, tail client.Tail, cfg config.Config, words string, now time.Time) []byte {
	measure(dir, adapter, p, tail, cfg, now)
	st, _ := advisor.Load(dir, p.Session)
	handoffDir := handoffFolder(p.Dir)
	written := ""
	if st.Proposed != "" {
		written = lastHandoff(handoffDir, st.Proposed+"-")
	}
	// The advice path's own read: this is an advice, it spends the budget and
	// arms the reminder, and the compact line it also asks for is what the
	// largest tool results make precise.
	body, ok := recordAdvice(dir, adapter, p, st, tail.CacheTTL, adapter.ReadTail(p, "", true, true, "").Outputs, now, written != "")
	if !ok {
		return nil
	}
	focus := ""
	if words != "" {
		focus = " The user's words after the command say what to stress: " + strconv.Quote(words) + "."
	}
	update := ""
	if written != "" {
		update = " The handoff " + filepath.Join(handoffDir, written) + " is already written in this session: update it in place" +
			" with what changed since (current state, what was checked, decisions, next steps, the user's latest request)," +
			" keeping its first lines, instead of writing another file."
	}
	message := handoffAskedPrefix + "."
	if st.Size > 0 {
		message = handoffAskedPrefix + " at " + cli.TokensK(float64(st.Size)) + " tokens."
	}
	opening := strings.NewReplacer("{command}", adapter.Commands().Handoff, "{focus}", focus, "{update}", update).Replace(handoffOpening)
	reply, err := adapter.Reply(message, opening+body)
	if err != nil {
		return nil
	}
	return reply
}

// askAdvise answers the advise command at any size: it records the size as for
// any prompt, then records the advice as a threshold one, so the budget is
// spent, the stop hook's reminder works, and a handoff the model writes gets
// its name, parent and thread. Which of the three options fits is left to the
// model: the user asked for the advice, not for one of its options.
func askAdvise(dir string, adapter client.Adapter, p client.Prompt, tail client.Tail, cfg config.Config, now time.Time) []byte {
	measure(dir, adapter, p, tail, cfg, now)
	st, _ := advisor.Load(dir, p.Session)
	// The advice path's own read, as a threshold advice makes: the body it
	// sends is the same one, the largest tool results included.
	body, ok := recordAdvice(dir, adapter, p, st, tail.CacheTTL, adapter.ReadTail(p, "", true, true, "").Outputs, now, false)
	if !ok {
		return nil
	}
	message := adviseAskedPrefix + "."
	if st.Size > 0 {
		message = adviseAskedPrefix + " at " + cli.TokensK(float64(st.Size)) + " tokens."
	}
	reply, err := adapter.Reply(message, strings.ReplaceAll(adviseOpening, "{command}", adapter.Commands().Advise)+body)
	if err != nil {
		return nil
	}
	return reply
}

// writeBackNote reminds the model, on each prompt after the advice whose
// handoff was written, to keep that handoff up to date: it is written in the
// reply to the advised prompt, and what comes after would not be in it.
const writeBackNote = `Jalon: the handoff {path} was written at the last advice of this conversation and is not resumed yet.
Answer the user's message first. If this turn changes what the handoff records (current state, what was checked,
decisions, next steps, the user's latest request), update it with a short edit at the end of the turn; otherwise
leave it. Do not mention this note.`

// writeBack is the prompt hook's output for a prompt that gets no advice: the
// write-back note when the last advice's handoff was written and the session
// has not been compacted since (a compaction resets LastAdvised), else
// nothing. It writes nothing.
func writeBack(adapter client.Adapter, p client.Prompt, st advisor.Session) []byte {
	if st.Proposed == "" || st.LastAdvised == 0 {
		return nil
	}
	handoffDir := handoffFolder(p.Dir)
	written := lastHandoff(handoffDir, st.Proposed+"-")
	if written == "" {
		return nil
	}
	reply, err := adapter.Reply("", strings.ReplaceAll(writeBackNote, "{path}", filepath.Join(handoffDir, written)))
	if err != nil {
		return nil
	}
	return reply
}

// measure records the context size of the turn of p in the session's state,
// read from the transcript's tail, with the floor when the state holds none,
// and runs the advisor. It returns the state, and true when a reset is advised.
func measure(dir string, adapter client.Adapter, p client.Prompt, tail client.Tail, cfg config.Config, now time.Time) (advisor.Session, bool) {
	// The size is read from the client's own record of the conversation, so
	// the hook needs no status line.
	if tail.Size <= 0 {
		// A session's first prompt has no size yet: its ID still tells the stop
		// hook its turn.
		if p.ID != "" {
			_ = advisor.SetPrompt(dir, p.Session, p.ID)
		}
		return advisor.Session{}, false
	}
	if advisor.Record(dir, p.Session, tail.Size, now, p.ID, tail.Typed, tail.Compacted) != nil {
		return advisor.Session{}, false
	}
	st, ok := advisor.Load(dir, p.Session)
	if !ok {
		return st, false
	}
	// The floor is what the conversation starts with, read once from the head
	// of the transcript and kept; the first advice counts the growth above it.
	if st.Floor == 0 {
		if floor, ok := adapter.ContextFloor(p); ok && advisor.SetFloor(dir, p.Session, floor) == nil {
			st.Floor = floor
		}
	}
	advice, _ := advisor.Advise(advisor.State{LastAdvised: st.LastAdvised}, st.Size, st.Floor,
		advisor.Config{AdviseTokens: cfg.Context.AdviseTokens, StepTokens: cfg.Context.AdviseStepTokens})
	return st, advice.Kind == advisor.Reset
}

// recordAdvice does what an advice at the state's size needs before it is
// shown: it names the next handoff, creates its folder, and records the advice
// at the prompt of p, so the next prompt does not repeat it. With keep, it
// keeps the state's proposed name, parent and thread instead. It returns the
// instruction body, filled in, with the cache lifetime ttl when it is not 0
// and the largest tool results outputs names when there are any.
func recordAdvice(dir string, adapter client.Adapter, p client.Prompt, st advisor.Session, ttl time.Duration, outputs []transcript.Output, now time.Time, keep bool) (string, bool) {
	handoffDir := handoffFolder(p.Dir)
	parent, thread, name := st.Parent, st.Thread, st.Proposed
	if !keep {
		// A handoff written from the last advice's name is the parent of the next one.
		if st.Proposed != "" {
			if written := lastHandoff(handoffDir, st.Proposed+"-"); written != "" {
				parent = written
			}
		}
		if thread == "" {
			var err error
			if thread, err = newThreadID(threadRand); err != nil {
				return "", false
			}
		}
		name = now.Format("2006-01-02") + "/" + now.Format("1504") + "-" + thread
	}
	// The folder is best effort: the advice is given even when it cannot be made.
	if p.Dir != "" {
		_ = ensureHandoffFolder(projectRoot(p.Dir))
	}
	// Record the advice before it is shown, so the next prompt does not repeat it.
	// A handoff asked before the first size is known records no advised size.
	if st.Size > 0 {
		_ = advisor.MarkAdvised(dir, p.Session, st.Size, now, p.ID, adviceVersion())
	}
	_ = advisor.SetHandoff(dir, p.Session, parent, thread, name)
	return fillBody(adapter, handoffDir, name, handoffHeader(parent, p.Session), ttl, outputs), true
}

// handoffFolder is the handoff folder of the project in dir, relative when the
// client gave no directory.
func handoffFolder(dir string) string {
	if dir == "" {
		return filepath.Join(".jalon", "handoffs")
	}
	return filepath.Join(projectRoot(dir), ".jalon", "handoffs")
}

// handoffHeader is what the instruction asks the handoff's first lines to be.
func handoffHeader(parent, session string) string {
	if parent != "" {
		return fmt.Sprintf(`Its first lines are "Follows: %s" and "Session: %s".`, parent, session)
	}
	return fmt.Sprintf(`Its first line is "Session: %s".`, session)
}

// fillBody is the instruction body for the handoff name prefix name in
// handoffDir, with the client's commands, when ttl is not 0 the cache line,
// and the largest tool results of outputs when there are any.
func fillBody(adapter client.Adapter, handoffDir, name, header string, ttl time.Duration, outputs []transcript.Output) string {
	cmds := adapter.Commands()
	cache := ""
	if ttl > 0 {
		cache = strings.ReplaceAll(cacheLine, "{ttl}", cacheLifetime(ttl))
	}
	// {resume} and {cache} go first: the line {resume} puts in holds {dir} and {name}.
	body := strings.NewReplacer("{resume}", resumeLine(cmds), "{cache}", cache, "{update}", updateLine(cmds)).Replace(instructionBody)
	return strings.NewReplacer(
		"{dir}", handoffDir,
		"{name}", name,
		"{header}", header,
		"{clear}", cmds.Clear,
		"{compact}", cmds.Compact,
		"{outputs}", outputsList(outputs),
	).Replace(body)
}

// threadRand is where new thread IDs are drawn from; tests replace it.
var threadRand io.Reader = rand.Reader

// threadIDLen is the length of a thread ID, in characters of threadDigits.
const threadIDLen = 8

const threadDigits = "0123456789abcdefghijklmnopqrstuvwxyz"

// newThreadID draws a thread ID from r. Bytes from 252 up are dropped, so each
// of the 36 digits is equally likely (252 = 7 × 36).
func newThreadID(r io.Reader) (string, error) {
	id := make([]byte, 0, threadIDLen)
	b := make([]byte, 16)
	for len(id) < threadIDLen {
		if _, err := io.ReadFull(r, b); err != nil {
			return "", err
		}
		for _, c := range b {
			if c < 252 && len(id) < threadIDLen {
				id = append(id, threadDigits[c%36])
			}
		}
	}
	return string(id), nil
}

// handoffName matches a handoff name with a thread: date and time, thread ID,
// slug. The date is a day folder (2026-10-09/1358-...) or, in a flat name with no
// day folder, part of the file name (2026-10-09-1358-...).
var handoffName = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}[-/]\d{4}-([0-9a-z]{8})-.+\.md$`)

// threadOf is the thread ID in a handoff name, "" for a name without one.
func threadOf(name string) string {
	if m := handoffName.FindStringSubmatch(name); m != nil {
		return m[1]
	}
	return ""
}

// resumedHandoff is the name, relative to the handoff folder of root, of the
// last existing handoff that text names by its path, "" when there is none.
func resumedHandoff(text, root string) string {
	found := ""
	for _, m := range handoff.Mentions(text) {
		if !m.In(root) {
			continue
		}
		if fi, err := os.Stat(filepath.Join(root, ".jalon", "handoffs", m.Name)); err == nil && fi.Mode().IsRegular() {
			found = m.Name
		}
	}
	return found
}

// lastHandoff is the name, relative to folder, of the last handoff in name
// order that starts with prefix, "" when there is none. A prefix with a day
// folder, 2026-10-09/1358-r4sefxw4-, is looked up in that day folder.
func lastHandoff(folder, prefix string) string {
	day := ""
	if i := strings.LastIndex(prefix, "/"); i >= 0 {
		day, prefix = prefix[:i+1], prefix[i+1:]
	}
	entries, err := os.ReadDir(filepath.Join(folder, day))
	if err != nil {
		return ""
	}
	last := ""
	for _, e := range entries {
		if n := e.Name(); e.Type().IsRegular() && strings.HasPrefix(n, prefix) && strings.HasSuffix(n, ".md") {
			last = day + n // ReadDir sorts by name
		}
	}
	return last
}

// projectRoot is the git top level of dir, or dir itself when it is not inside
// a git repository. A top level is the nearest parent holding a .git entry,
// a directory, or a file for a worktree or a submodule.
func projectRoot(dir string) string {
	for d := dir; ; {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return d
		}
		parent := filepath.Dir(d)
		if parent == d {
			return dir
		}
		d = parent
	}
}

// ensureHandoffFolder creates <root>/.jalon/handoffs, and
// <root>/.jalon/.gitignore holding "*" when there is none, so the folder is
// never committed. The folders it creates are private to the user: handoffs
// summarise conversations. The day folder is left to the model's write, so an
// advice not taken leaves no empty day folder. It never changes an existing
// file, and creates nothing when .jalon or handoffs is a symlink or a file,
// which could lead outside the project.
func ensureHandoffFolder(root string) error {
	dir := filepath.Join(root, ".jalon")
	for _, d := range []string{dir, filepath.Join(dir, "handoffs")} {
		if fi, err := os.Lstat(d); err == nil && !fi.IsDir() {
			return fmt.Errorf("%s is not a directory", d)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "handoffs"), 0o700); err != nil {
		return err
	}
	// #nosec G302 -- a .gitignore in the user's project is readable like any
	// other project file.
	f, err := os.OpenFile(filepath.Join(dir, ".gitignore"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = f.WriteString("*\n")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
