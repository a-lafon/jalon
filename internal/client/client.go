// Package client is the contract between Jalon and a coding agent. Everything
// the context advisor needs from a client goes through an Adapter, so supporting
// another client means one new package that implements it, plus its
// registration in cmd/jalon. The advisor, the state file and the handoff folder
// know nothing of any client.
package client

import (
	"time"

	"github.com/a-lafon/jalon/internal/transcript"
)

// Prompt is a prompt event as the client reports it.
type Prompt struct {
	// Session is the client's session ID, used as the state file name.
	Session string
	// ID is the prompt's ID, "" when the client gives none. The stop event of
	// the turn the prompt starts carries the same ID.
	ID string
	// Dir is the project directory, where the handoff folder is found. It is the
	// directory the session started in when the client says so, else its
	// working directory.
	Dir string
	// Human is false for prompts a person did not write: notices, messages from
	// other agents, background task reports.
	Human bool
	// Text is the prompt as it was written, where a resume from a handoff
	// shows as the handoff's path.
	Text string
	// Ref is a client-specific handle to find the context size. Claude Code: the
	// transcript path.
	Ref string
}

// Tail is what the end of the client's record of the conversation shows.
type Tail struct {
	// Size is the size in tokens of the main conversation's context, 0 when it
	// cannot be told.
	Size int
	// CacheTTL is how long the client's prompt cache keeps the context, as the
	// request that gave Size wrote it; 0 when it cannot be told.
	CacheTTL time.Duration
	// Typed is true when it was looked for and shows a prompt typed by a
	// person, not sent by a program; when a prompt ID was asked for, only that
	// prompt counts.
	Typed bool
	// Section is true when a message of the turn held a Jalon section. It is
	// looked for only with a prompt ID, which bounds the turn, since the model
	// gives the section before the handoff file and so need not end with it.
	Section bool
	// Advised and Reminded are true when an entry of the turn holds a Jalon
	// advice, or the stop hook's reminder of one. They are looked for in the
	// same part as Section, so both are seen or neither is: a stop hook that
	// already blocked the turn reminds only when it sees the advice and no
	// reminder.
	Advised, Reminded bool
	// Compacted is true when the record shows the conversation was compacted
	// since the prompt the read was bounded at. It is bounded by what was read:
	// a compaction further back than that, or than the part the client's record
	// was read from, shows as false.
	Compacted bool
	// Outputs are the largest tool results the read found, largest first, at
	// most three. They cover only the part of the conversation that was read
	// and, back from its end, no further than a compaction, since what precedes
	// one is no longer in the context: they are the largest Jalon could see and
	// not the largest there are. Their sizes are the bytes of the result's own
	// text, an estimate, never a token count. A result whose call was not read
	// keeps its size and has no tool name: none is guessed. They are collected
	// only by the read that looks for a typed prompt, the one a caller makes
	// when it is about to advise, and that read gives up collecting rather
	// than overrun its budget, so an empty list means nothing more than that.
	Outputs []transcript.Output
}

// Stop is a stop event: the model ended its turn.
type Stop struct {
	// Prompt holds the session, the ID of the prompt that started the turn, the
	// project directory and the handle to find the context size; its Human and
	// Text are not set.
	Prompt
	// Blocked is true when the stop hook already blocked the end of this turn.
	Blocked bool
	// LastMessage is the text of the turn's last assistant message.
	LastMessage string
}

// Stopper is implemented by adapters whose client has a stop hook, run when the
// model ends its turn.
type Stopper interface {
	// ReadStop parses the client's stop hook input.
	ReadStop(stdin []byte) (Stop, error)
	// StopReply formats a stop hook output that blocks the end of the turn:
	// reason goes to the model, which goes on, and userMessage, when not "", to
	// the user.
	StopReply(reason, userMessage string) ([]byte, error)
}

// Subagent is a tool event inside a subagent: the session it runs in, its own
// ID, and a client-specific handle to its record.
type Subagent struct {
	Session, Agent string
	// Ref is the handle to the subagent's own record. Claude Code: its
	// transcript path.
	Ref string
}

// SubagentAdvisor is implemented by adapters whose client runs a hook inside
// subagents, on their tool calls, that can add context to the subagent's model.
type SubagentAdvisor interface {
	// ReadSubagent parses the hook input; false when the hook did not fire in
	// a subagent.
	ReadSubagent(stdin []byte) (Subagent, bool)
	// SubagentTail reads the end of the subagent's record: Size only.
	SubagentTail(Subagent) Tail
	// SubagentFloor is the size of the subagent's first request, false when it
	// cannot be told yet.
	SubagentFloor(Subagent) (int, bool)
	// SubagentReply formats the hook output that gives modelContext to the
	// subagent's model.
	SubagentReply(modelContext string) ([]byte, error)
}

// Commands are what the user types to reset a context in this client.
type Commands struct {
	Clear   string // starts an empty conversation, e.g. "/clear"
	Compact string // compacts the conversation, e.g. "/compact"
	// Include is the prefix that attaches a file to a prompt, followed by its
	// absolute path, e.g. "@".
	Include string
	// Resume resumes from a handoff, followed by its absolute path, e.g.
	// "/jalon-resume"; "" when the client has no such command installed.
	Resume string
	// Handoff asks the prompt hook for a handoff now, e.g. "/jalon-handoff";
	// "" when the client has no such command installed.
	Handoff string
	// Advise asks the prompt hook for the reset advice now, e.g.
	// "/jalon-advise"; "" when the client has no such command installed.
	Advise string
}

// Adapter is everything Jalon needs from one client.
type Adapter interface {
	// Name is the value of --client.
	Name() string
	// ReadPrompt parses the client's prompt hook input.
	ReadPrompt(stdin []byte) (Prompt, error)
	// IsTyped tells a prompt a person typed from one a program or a notice
	// sent, by its text, as ReadPrompt sets Prompt.Human; the context report
	// replays the hook with it.
	IsTyped(prompt string) bool
	// ReadTail reads the end of the conversation of p once: the context size,
	// and with typed, whether a prompt typed by a person shows, the one with ID
	// promptID when it is not "". Looking for a typed prompt can read much
	// further back, so it is asked for only before advice. A compaction is
	// looked for back to the prompt with ID since, the last one the caller
	// recorded, and through what was read when it is "". With collect, which
	// needs typed, the read also brings Outputs; it costs the walk of the whole
	// window, so only a caller that uses them asks for it.
	ReadTail(p Prompt, promptID string, typed, collect bool, since string) Tail
	// ContextFloor is the size in tokens of the conversation's first request,
	// which a reset cannot remove, and false when it cannot be told yet.
	ContextFloor(Prompt) (int, bool)
	// Commands returns the client's reset commands.
	Commands() Commands
	// Reply formats the hook output: a message for the user, none when "", and
	// context for the model.
	Reply(userMessage, modelContext string) ([]byte, error)
	// StatusSize reads the context size and the session ID ("" when the input has
	// none) from the client's status line input, and false for the size when
	// the input has none or the client has no status line.
	StatusSize(stdin []byte) (size int, session string, ok bool)
}

// Installer is implemented by adapters that can install Jalon's commands into
// their client's settings. jalon init reads and writes the file; an Installer
// only transforms its content, and returns it unchanged when nothing changes.
type Installer interface {
	// SettingsPath is the client's default settings file.
	SettingsPath() (string, error)
	// Install returns the settings with the hooks running exe, the subagent
	// hook only with subagents, and what display asks of the status line, plus
	// what it did and why.
	Install(settings []byte, exe string, display Display, subagents bool) ([]byte, []string, error)
	// Uninstall returns the settings without the commands Jalon installed.
	Uninstall(settings []byte) ([]byte, []string, error)
}

// Display is how jalon init shows the pole, besides the advice.
type Display int

const (
	// NoDisplay leaves the status line as it is.
	NoDisplay Display = iota
	// StatusLine installs Jalon's status line when there is none.
	StatusLine
	// Mod removes Jalon's status line: a mod the client installs draws the pole.
	Mod
)

// Runner runs a command of the client's own CLI and returns its standard
// output, with an error when it cannot start, wrapping exec.ErrNotFound when
// the command is not found, or when it exits with a failure.
type Runner func(name string, args ...string) ([]byte, error)

// ModInstaller is implemented by adapters whose client draws the pole with a
// mod that the client's own CLI installs; jalon init runs the commands through
// a Runner.
type ModInstaller interface {
	// CheckMod tells whether the client can install the mod, before anything is
	// written.
	CheckMod(run Runner) error
	// InstallMod installs the mod, which runs exe, or with dryRun says what it
	// would run.
	InstallMod(run Runner, exe string, dryRun bool) (string, error)
	// UninstallMod removes the mod, or with dryRun says what it would run. A mod
	// that is not installed is not an error.
	UninstallMod(run Runner, dryRun bool) (string, error)
	// ReadMod tells what the settings record of the mod, without running
	// anything; settings it cannot read show no mod.
	ReadMod(settings []byte) ModState
}

// SkillInstaller is implemented by adapters whose client takes user skills,
// which give Jalon's commands to the user. jalon init reads and writes the
// files; a SkillInstaller only gives their paths and content.
type SkillInstaller interface {
	// Skills is Jalon's set of skills, each file in the user's client folder
	// with the content jalon init writes; exe is the jalon the hooks run.
	Skills(exe string) ([]Skill, error)
	// RetiredSkills are the skill files of earlier versions, which jalon init
	// removes when they hold the marker.
	RetiredSkills() ([]string, error)
	// OwnsSkill tells whether content holds the marker of a skill Jalon wrote.
	OwnsSkill(content []byte) bool
}

// Skill is one skill file and its content.
type Skill struct {
	Path    string
	Content []byte
}

// ModState is the mod as the client's settings record it.
type ModState struct {
	// Installed is true when the settings list the mod, enabled or not.
	Installed bool
	Enabled   bool
	// Binary is the jalon the mod runs, a path or a name on the PATH.
	Binary string
}
