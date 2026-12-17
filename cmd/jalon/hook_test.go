package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	mathrand "math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/a-lafon/jalon/internal/advisor"
	"github.com/a-lafon/jalon/internal/client/claudecode"
	"github.com/a-lafon/jalon/internal/transcript"
)

// afterTests holds what TestMain removes once every test has run.
var afterTests []string

// TestMain lifts the time limits of the hook and the status line: a test's
// output must not depend on how fast the runner is.
func TestMain(m *testing.M) {
	hookTimeout, statuslineTimeout = time.Hour, time.Hour
	code := m.Run()
	for _, p := range afterTests {
		os.RemoveAll(p)
	}
	os.Exit(code)
}

// useHome points ~ at a temporary folder, so the state files never touch the real one.
func useHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	// A shell or a hook that exported it would move every handoff folder.
	t.Setenv("CLAUDE_PROJECT_DIR", "")
	// Thread IDs are drawn from a fixed seed, so outputs compare byte for byte.
	saved := threadRand
	threadRand = mathrand.NewChaCha8([32]byte{})
	t.Cleanup(func() { threadRand = saved })
	return filepath.Join(home, ".jalon", "sessions")
}

// configWith writes a config file holding the given YAML.
func configWith(t *testing.T, yaml string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// runStatus runs the status line without color, so outputs compare as text.
func runStatus(t *testing.T, configPath, stdin string) string {
	t.Helper()
	t.Setenv("NO_COLOR", "1")
	var out bytes.Buffer
	if err := runStatusline(context.Background(), []string{"-config", configPath}, strings.NewReader(stdin), &out); err != nil {
		t.Fatalf("statusline: %v", err)
	}
	return out.String()
}

func statusInput(session string, tokens any) string {
	b, _ := json.Marshal(map[string]any{"session_id": session, "context_window": map[string]any{"total_input_tokens": tokens}})
	return string(b)
}

func TestStatuslinePrintsTheContextSize(t *testing.T) {
	tests := map[string]struct {
		tokens int
		want   string
	}{
		"empty":               {80_000, "jalon ▱▱▱ 80K\n"},
		"one band":            {135_000, "jalon ▰▱▱ 135K\n"},
		"two bands":           {180_000, "jalon ▰▰▱ 180K\n"},
		"above the threshold": {270_000, "jalon ▰▰▰ 270K · reset advised\n"},
		"at the threshold":    {240_000, "jalon ▰▰▰ 240K · reset advised\n"},
		"rounds to thousands": {45_600, "jalon ▱▱▱ 46K\n"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			// A session that started at 40K.
			if err := advisor.SetFloor(useHome(t), "s1", 40_000); err != nil {
				t.Fatal(err)
			}
			if got := runStatus(t, configWith(t, ""), statusInput("s1", tt.tokens)); got != tt.want {
				t.Errorf("output = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestStatuslineCountsTheGrowthAboveTheFloorOfTheSession(t *testing.T) {
	tests := map[string]struct {
		session string
		floor   int // the floor in the session's state file, -1 for no state file
		tokens  int
		want    string
	}{
		"grown above the floor":      {"s1", 66_000, 230_000, "jalon ▰▰▰ 230K · reset advised\n"},
		"heavy start":                {"s1", 212_000, 230_000, "jalon ▱▱▱ 230K\n"},
		"heavy start, grown":         {"s1", 212_000, 362_000, "jalon ▰▰▰ 362K · reset advised\n"},
		"heavy start, on the way":    {"s1", 212_000, 330_000, "jalon ▰▰▱ 330K\n"},
		"state file without a floor": {"s1", 0, 230_000, "jalon ▱▱▱ 230K\n"},
		"no state file":              {"s1", -1, 230_000, "jalon ▱▱▱ 230K\n"},
		"no session ID":              {"", 66_000, 230_000, "jalon ▱▱▱ 230K\n"},
		"unsafe session ID":          {"../x", 66_000, 230_000, "jalon ▱▱▱ 230K\n"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			dir := useHome(t)
			// A file the unsafe ID would reach, and the state of the safe one.
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(filepath.Dir(dir), "x.json"), []byte(`{"floor":1000}`), 0o600); err != nil {
				t.Fatal(err)
			}
			if tt.floor >= 0 {
				if err := advisor.SetFloor(dir, "s1", tt.floor); err != nil {
					t.Fatal(err)
				}
			}
			cfg := configWith(t, thresholdsConfig)
			before := snapshot(t, filepath.Dir(dir))
			if got := runStatus(t, cfg, statusInput(tt.session, tt.tokens)); got != tt.want {
				t.Errorf("output = %q, want %q", got, tt.want)
			}
			if after := snapshot(t, filepath.Dir(dir)); after != before {
				t.Errorf("the status line wrote a file:\nbefore %s\nafter  %s", before, after)
			}
		})
	}
}

// snapshot lists the files under root with their sizes and modification times.
func snapshot(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "%s %d %d\n", path, fi.Size(), fi.ModTime().UnixNano())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestStatuslineSaysAdvisedOnlyWhenTheAdvisorIsEnabled(t *testing.T) {
	useHome(t)
	off := configWith(t, "context:\n  enabled: false\n  advise_tokens: 200000\n  advise_step_tokens: 150000\n  stale_after_turns: 5\n")
	if got := runStatus(t, off, statusInput("s1", 230_000)); got != "jalon 230K\n" {
		t.Errorf("output = %q, want the size without pole or advice", got)
	}
}

func TestPoleBandsFillAtEachThirdOfTheThreshold(t *testing.T) {
	tests := map[string]struct{ growth, want int }{
		"shrunk below the floor": {-5_000, 0},
		"no growth":              {0, 0},
		"just below a third":     {66_666, 0},
		"a third":                {66_667, 1},
		"just below two thirds":  {133_333, 1},
		"two thirds":             {133_334, 2},
		"just below the advice":  {199_999, 2},
		"the advice":             {200_000, 3},
		"far above":              {900_000, 3},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if got := poleBands(tt.growth, 200_000); got != tt.want {
				t.Errorf("poleBands(%d, 200000) = %d, want %d", tt.growth, got, tt.want)
			}
		})
	}
}

func TestStatuslineColorsTheFilledBands(t *testing.T) {
	if err := advisor.SetFloor(useHome(t), "s1", 40_000); err != nil {
		t.Fatal(err)
	}
	cfg := configWith(t, "")
	tests := map[string]struct {
		noColor string
		tokens  int
		want    string
	}{
		"one band":     {"", 135_000, "jalon \x1b[38;2;232;56;27m▰\x1b[0m▱▱ 135K\n"},
		"full":         {"", 270_000, "jalon \x1b[38;2;232;56;27m▰▰▰\x1b[0m 270K · reset advised\n"},
		"empty":        {"", 80_000, "jalon ▱▱▱ 80K\n"},
		"NO_COLOR set": {"1", 135_000, "jalon ▰▱▱ 135K\n"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Setenv("NO_COLOR", tt.noColor)
			var out bytes.Buffer
			if err := runStatusline(context.Background(), []string{"-config", cfg}, strings.NewReader(statusInput("s1", tt.tokens)), &out); err != nil {
				t.Fatalf("statusline: %v", err)
			}
			if got := out.String(); got != tt.want {
				t.Errorf("output = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestStatuslineIsSilentOnAnyFailure(t *testing.T) {
	useHome(t)
	cfg := configWith(t, "")
	tests := map[string]struct{ cfg, stdin string }{
		"null count (after /compact)": {cfg, statusInput("s1", nil)},
		"count missing":               {cfg, `{"session_id":"s1","context_window":{}}`},
		"no context window":           {cfg, `{"session_id":"s1"}`},
		"zero count":                  {cfg, statusInput("s1", 0)},
		"input is not JSON":           {cfg, `not json`},
		"empty input":                 {cfg, ``},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if got := runStatus(t, tt.cfg, tt.stdin); got != "" {
				t.Errorf("output = %q, want nothing", got)
			}
		})
	}
}

// A config that does not load is the one failure the status line says out loud:
// it is permanent until the file is edited, and silence there reads as a Jalon
// that is not installed.
func TestStatuslineNamesABadConfig(t *testing.T) {
	useHome(t)
	for name, cfg := range map[string]string{
		"does not parse":       "listen: [\n",
		"has an unknown field": "colour: blue\n",
	} {
		t.Run(name, func(t *testing.T) {
			if got := runStatus(t, configWith(t, cfg), statusInput("s1", 5000)); got != "jalon: bad config\n" {
				t.Errorf("output = %q, want the bad config line", got)
			}
		})
	}
}

type hookOutput struct {
	SystemMessage      string `json:"systemMessage"`
	HookSpecificOutput struct {
		HookEventName     string `json:"hookEventName"`
		AdditionalContext string `json:"additionalContext"`
	} `json:"hookSpecificOutput"`
}

var hookNow = time.Date(2026, 10, 12, 9, 0, 0, 0, time.UTC)

func runPrompt(t *testing.T, configPath, stdin string) string {
	t.Helper()
	var out bytes.Buffer
	if err := runPromptHook(context.Background(), []string{"-config", configPath}, strings.NewReader(stdin), &out, hookNow); err != nil {
		t.Fatalf("hook: %v", err)
	}
	return out.String()
}

// transcriptFile is where hookInput says the session's transcript is.
func transcriptFile(session string) string {
	return filepath.Join(os.Getenv("HOME"), "transcripts", session+".jsonl")
}

// assistantLine is a main-conversation assistant entry whose usage sums to size.
func assistantLine(size int) string {
	return fmt.Sprintf(`{"type":"assistant","isSidechain":false,"message":{"role":"assistant","usage":{"input_tokens":2,"cache_creation_input_tokens":%d,"cache_read_input_tokens":%d,"output_tokens":9}}}`+"\n", size/4, size-size/4-2)
}

// typedPrompt is the transcript entry of a prompt a person typed: Claude Code
// writes it after the prompt hook ran, with origin kind "human". A claude -p
// prompt has no origin.
func typedPrompt(promptID string) string {
	return fmt.Sprintf(`{"type":"user","isSidechain":false,"promptId":%q,"origin":{"kind":"human"},"message":{"role":"user","content":"hi"}}`+"\n", promptID)
}

// toolUseLine is an assistant entry making one tool call, whose input holds
// the one field given.
func toolUseLine(id, name, field, value string) string {
	return fmt.Sprintf(`{"type":"assistant","isSidechain":false,"message":{"role":"assistant","content":[{"type":"tool_use","id":%q,"name":%q,"input":{%q:%q}}]}}`+"\n", id, name, field, value)
}

// toolResultLine is a user entry carrying the result of one tool call, n
// characters long.
func toolResultLine(id string, n int) string {
	return fmt.Sprintf(`{"type":"user","isSidechain":false,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":%q,"content":%q}]}}`+"\n", id, strings.Repeat("x", n))
}

// programPrompt is the transcript entry of a prompt claude -p sent.
func programPrompt(promptID string) string {
	return fmt.Sprintf(`{"type":"user","isSidechain":false,"promptId":%q,"message":{"role":"user","content":"run the task"}}`+"\n", promptID)
}

// sectionLine is the transcript entry of an assistant message that gave the
// Jalon section, as Claude Code writes it: content as a list of blocks.
func sectionLine() string {
	return `{"type":"assistant","isSidechain":false,"message":{"role":"assistant","content":[{"type":"text","text":"Voilà.\n\n> **Jalon** — Handoff : …"}]}}` + "\n"
}

// appendTranscript appends lines to the session's transcript.
func appendTranscript(t *testing.T, session string, lines ...string) {
	t.Helper()
	path := transcriptFile(session)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, l := range lines {
		if _, err := f.WriteString(l); err != nil {
			t.Fatal(err)
		}
	}
}

// startSize is the size of the first request of the transcripts the tests build:
// the floor, which the first advice counts its growth from.
const startSize = 50_000

// thresholdsConfig sets the thresholds the sizes in the hook and status line
// tests are chosen against, the ones the client-hooks scenarios state, so they
// do not move with the default.
const thresholdsConfig = "context:\n  advise_tokens: 150000\n  advise_step_tokens: 150000\n"

// hookState gives a session a transcript of a first request of startSize and a
// last one of the given size, under a temporary home, and returns the state
// folder and a config holding thresholdsConfig.
func hookState(t *testing.T, session string, size int) (dir, configPath string) {
	t.Helper()
	dir = useHome(t)
	appendTranscript(t, session, typedPrompt("p0"), assistantLine(startSize), assistantLine(size))
	return dir, configWith(t, thresholdsConfig)
}

func hookInput(session, cwd string) string {
	return hookInputText(session, cwd, "hi")
}

func hookInputText(session, cwd, prompt string) string {
	b, _ := json.Marshal(map[string]string{"session_id": session, "cwd": cwd, "transcript_path": transcriptFile(session), "hook_event_name": "UserPromptSubmit", "prompt": prompt})
	return string(b)
}

// gitRepo returns a temporary directory that is a git repository root.
func gitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestHookResumesWithTheSkillWhenInstalled(t *testing.T) {
	_, cfg := hookState(t, "s1", 212_000)
	repo := gitRepo(t)
	writeJalonSkills(t)
	var out hookOutput
	if err := json.Unmarshal([]byte(runPrompt(t, cfg, hookInput("s1", repo))), &out); err != nil {
		t.Fatal(err)
	}
	ctxt := out.HookSpecificOutput.AdditionalContext
	if !regexp.MustCompile(`then /jalon-resume `+regexp.QuoteMeta(repo)+`/\.jalon/handoffs/2026-10-12/0900-[0-9a-z]{8}-<short-slug>\.md \(the full path\), with nothing after it\.`).MatchString(ctxt) ||
		strings.Contains(ctxt, "then @") || strings.Contains(ctxt, "{") {
		t.Errorf("additionalContext = %q", ctxt)
	}
}

func TestHookAdvisesWhenTheThresholdIsCrossed(t *testing.T) {
	dir, cfg := hookState(t, "s1", 212_000)
	repo := gitRepo(t)
	sub := filepath.Join(repo, "pkg", "deep")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	raw := runPrompt(t, cfg, hookInput("s1", sub))
	var out hookOutput
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, raw)
	}
	if out.SystemMessage != "Jalon: context at 212K tokens, a reset proposal follows the answer." {
		t.Errorf("systemMessage = %q", out.SystemMessage)
	}
	ctxt := out.HookSpecificOutput.AdditionalContext
	if out.HookSpecificOutput.HookEventName != "UserPromptSubmit" ||
		!strings.Contains(ctxt, "holds about 212K tokens of context") ||
		!regexp.MustCompile(`Give the section first, then write\s+`+regexp.QuoteMeta(repo)+`/\.jalon/handoffs/2026-10-12/0900-[0-9a-z]{8}-<short-slug>\.md`).MatchString(ctxt) ||
		!regexp.MustCompile(`then @`+regexp.QuoteMeta(repo)+`/\.jalon/handoffs/2026-10-12/0900-[0-9a-z]{8}-<short-slug>\.md`).MatchString(ctxt) ||
		!strings.Contains(ctxt, `Its first line is "Session: s1".`) ||
		!strings.Contains(ctxt, "/compact <what to keep;") ||
		strings.Contains(ctxt, "{") {
		t.Errorf("additionalContext = %q", ctxt)
	}

	// The handoff folder is at the git top level, ignored by itself; the day
	// folder is left to the model's write.
	if fi, err := os.Stat(filepath.Join(repo, ".jalon", "handoffs")); err != nil || !fi.IsDir() {
		t.Errorf("handoff folder at the repository root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repo, ".jalon", "handoffs", "2026-10-12")); err == nil {
		t.Error("the day folder was created before any handoff")
	}
	if b, _ := os.ReadFile(filepath.Join(repo, ".jalon", ".gitignore")); string(b) != "*\n" {
		t.Errorf(".gitignore = %q, want *", b)
	}
	if _, err := os.Stat(filepath.Join(sub, ".jalon")); err == nil {
		t.Error("a .jalon folder was created below the repository root")
	}

	// Delivered: the step now counts from here, and the next prompt is silent.
	if got, _ := advisor.Load(dir, "s1"); got.LastAdvised != 212_000 || got.Size != 212_000 {
		t.Errorf("last advised = %d, want 212000", got.LastAdvised)
	}
	if again := runPrompt(t, cfg, hookInput("s1", repo)); again != "" {
		t.Errorf("second prompt output = %q, want nothing", again)
	}
}

func TestHookStaysSilentWithinTheStepAndAdvisesAfterIt(t *testing.T) {
	_, cfg := hookState(t, "s1", 210_000)
	repo := gitRepo(t)
	if runPrompt(t, cfg, hookInput("s1", repo)) == "" {
		t.Fatal("the first crossing must advise")
	}
	appendTranscript(t, "s1", assistantLine(260_000))
	if got := runPrompt(t, cfg, hookInput("s1", repo)); got != "" {
		t.Errorf("within the step: output = %q, want nothing", got)
	}
	appendTranscript(t, "s1", assistantLine(365_000))
	if got := runPrompt(t, cfg, hookInput("s1", repo)); got == "" {
		t.Error("after the step the hook must advise again")
	}
}

func TestHookStepResetsAfterACompaction(t *testing.T) {
	dir, cfg := hookState(t, "s1", 210_000)
	repo := gitRepo(t)
	runPrompt(t, cfg, hookInput("s1", repo))
	// /compact: a boundary with the size it left, then the context grows again.
	appendTranscript(t, "s1", `{"type":"system","subtype":"compact_boundary","compactMetadata":{"trigger":"manual","preTokens":210000,"postTokens":22000}}`+"\n")
	if got := runPrompt(t, cfg, hookInput("s1", repo)); got != "" {
		t.Errorf("after the compaction: output = %q, want nothing", got)
	}
	if st, _ := advisor.Load(dir, "s1"); st.Size != 22_000 || st.LastAdvised != 0 {
		t.Errorf("state after compaction = %+v, want size 22000 and last advised 0", st)
	}
	appendTranscript(t, "s1", assistantLine(205_000))
	if got := runPrompt(t, cfg, hookInput("s1", repo)); got == "" {
		t.Error("the step was not reset: no advice at 205K after the compaction")
	}
}

// compactedTranscript gives the session the adapter's fixture as its
// transcript: advised at 274K, compacted to 77K, then grown back to 150K by
// fifteen entries a person did not type, then a typed prompt.
func compactedTranscript(t *testing.T, session string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "client", "claudecode", "testdata", "compacted-then-grown.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	appendTranscript(t, session, string(raw))
}

// A compaction no prompt measured: the work that reported back regrew the
// context past half of what it was, so the size test cannot see the reset.
func TestHookStepResetsAfterACompactionNoPromptMeasured(t *testing.T) {
	dir := useHome(t)
	cfg := configWith(t, thresholdsConfig)
	compactedTranscript(t, "s1")
	// What the hook recorded at the prompt before the compaction.
	if err := advisor.Record(dir, "s1", 293_000, hookNow, "p0", true, false); err != nil {
		t.Fatal(err)
	}
	if err := advisor.MarkAdvised(dir, "s1", 274_000, hookNow, "p0", ""); err != nil {
		t.Fatal(err)
	}
	if got := runPrompt(t, cfg, hookInput("s1", gitRepo(t))); got != "" {
		t.Errorf("output = %q, want nothing: the growth since the compaction owes no advice yet", got)
	}
	// 150000 * 2 is above 293000, so the size test alone keeps the advice.
	if st, _ := advisor.Load(dir, "s1"); st.Size != 150_000 || st.LastAdvised != 0 {
		t.Errorf("state = %+v, want size 150000 and last advised 0", st)
	}
}

func TestHookBelowTheThresholdDoesNothing(t *testing.T) {
	_, cfg := hookState(t, "s1", 120_000)
	repo := gitRepo(t)
	if got := runPrompt(t, cfg, hookInput("s1", repo)); got != "" {
		t.Errorf("output = %q, want nothing", got)
	}
	if _, err := os.Stat(filepath.Join(repo, ".jalon")); err == nil {
		t.Error("no .jalon folder must be created without advice")
	}
}

func TestHookOutsideAGitRepositoryUsesCwd(t *testing.T) {
	_, cfg := hookState(t, "s1", 300_000)
	dir := t.TempDir()
	if runPrompt(t, cfg, hookInput("s1", dir)) == "" {
		t.Fatal("expected advice")
	}
	if _, err := os.Stat(filepath.Join(dir, ".jalon", "handoffs")); err != nil {
		t.Errorf("handoffs folder in cwd: %v", err)
	}
}

func TestHookGitWorktreeFileMarksTheRoot(t *testing.T) {
	_, cfg := hookState(t, "s1", 300_000)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: /elsewhere\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "a")
	os.Mkdir(sub, 0o755)
	runPrompt(t, cfg, hookInput("s1", sub))
	if _, err := os.Stat(filepath.Join(root, ".jalon", "handoffs")); err != nil {
		t.Errorf("handoffs folder at the worktree root: %v", err)
	}
}

func TestHookNeverModifiesAnExistingGitignore(t *testing.T) {
	_, cfg := hookState(t, "s1", 300_000)
	repo := gitRepo(t)
	if err := os.MkdirAll(filepath.Join(repo, ".jalon"), 0o755); err != nil {
		t.Fatal(err)
	}
	own := filepath.Join(repo, ".jalon", ".gitignore")
	if err := os.WriteFile(own, []byte("keep-me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if runPrompt(t, cfg, hookInput("s1", repo)) == "" {
		t.Fatal("expected advice")
	}
	if b, _ := os.ReadFile(own); string(b) != "keep-me\n" {
		t.Errorf(".gitignore = %q, want it unchanged", b)
	}
	if _, err := os.Stat(filepath.Join(repo, ".jalon", "handoffs")); err != nil {
		t.Errorf("handoffs folder: %v", err)
	}
}

func TestHookStillAdvisesWhenTheFolderCannotBeCreated(t *testing.T) {
	_, cfg := hookState(t, "s1", 300_000)
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A cwd below a regular file: nothing can be created there.
	if got := runPrompt(t, cfg, hookInput("s1", filepath.Join(blocker, "sub"))); !strings.Contains(got, "additionalContext") {
		t.Errorf("output = %q, want the advice anyway", got)
	}
}

// Every opening leads into the same body, which has the model give the section
// first and write the handoff after it.
func TestHookOpeningsAskForTheSectionBeforeTheFile(t *testing.T) {
	for name, opening := range map[string]string{"prompt": promptOpening, "stop": stopOpening, "handoff": handoffOpening} {
		if !strings.Contains(opening, "before any file you write") || strings.Contains(opening, "end your reply") {
			t.Errorf("the %s opening asks for the section at the end of the reply: %q", name, opening)
		}
	}
}

// A client may not show the hook's message, so the model's recommendation must
// say where it comes from.
func TestHookInstructionStartsTheRecommendationWithJalon(t *testing.T) {
	_, cfg := hookState(t, "s1", 212_000)
	var out hookOutput
	if err := json.Unmarshal([]byte(runPrompt(t, cfg, hookInput("s1", gitRepo(t)))), &out); err != nil {
		t.Fatal(err)
	}
	if ctxt := out.HookSpecificOutput.AdditionalContext; !strings.Contains(ctxt, "give, before any file you write, a short section written as a Markdown blockquote") || !strings.Contains(ctxt, "first words are\n**Jalon** —") || !strings.Contains(ctxt, "do not repeat it in later replies") {
		t.Errorf("the instruction does not ask for a blockquote section starting with **Jalon** —, given once:\n%s", ctxt)
	}
}

// A fact written in one generation must still be true, or visibly no longer
// true, in the next: the clauses that tie each claim to the scope it holds on.
func TestHookInstructionTiesTheHandoffToItsScope(t *testing.T) {
	useHome(t)
	repo, cfg := gitRepo(t), configWith(t, thresholdsConfig)
	path := writeHandoff(t, repo, "2026-10-09/1358-r4sefxw4-advisor.md")
	ctxt := adviseAt(t, cfg, "s2", repo, "@"+path+" resume from it", 212_000, hookNow)
	for _, want := range []string{
		"when the work sits in a repository, the branch, worktree and base commit read from it now, never copied from the handoff it follows",
		"each naming the branch, commit or directory it was verified on",
		"one inherited from the handoff it follows is repeated only after checking it still holds",
		"every item the handoff it follows left open and this one does not carry, one line each: done, abandoned or moot, and why",
		"waiting for the user's OK, repeating there the constraints on what it may say",
		"a path outside the project, a scratchpad, a container or a port given with the fact it establishes and how to obtain it again",
	} {
		if !strings.Contains(ctxt, want) {
			t.Errorf("the instruction does not ask for %q:\n%s", want, ctxt)
		}
	}
}

func TestHookCreatesThePrivateFolders(t *testing.T) {
	_, cfg := hookState(t, "s1", 300_000)
	repo := gitRepo(t)
	if runPrompt(t, cfg, hookInput("s1", repo)) == "" {
		t.Fatal("expected advice")
	}
	for _, d := range []string{".jalon", ".jalon/handoffs"} {
		fi, err := os.Stat(filepath.Join(repo, d))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s is %v, want no access for group and others", d, fi.Mode().Perm())
		}
	}
}

func TestHookLeavesExistingFolderModes(t *testing.T) {
	_, cfg := hookState(t, "s1", 300_000)
	repo := gitRepo(t)
	existing := filepath.Join(repo, ".jalon")
	if err := os.Mkdir(existing, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(existing, 0o755); err != nil {
		t.Fatal(err)
	}
	if runPrompt(t, cfg, hookInput("s1", repo)) == "" {
		t.Fatal("expected advice")
	}
	if fi, _ := os.Stat(existing); fi.Mode().Perm() != 0o755 {
		t.Errorf(".jalon is %v, want it left at 0755", fi.Mode().Perm())
	}
}

func TestHookCreatesNothingThroughASymlink(t *testing.T) {
	tests := map[string]func(repo, outside string) error{
		".jalon":                func(repo, outside string) error { return os.Symlink(outside, filepath.Join(repo, ".jalon")) },
		".jalon/handoffs":       func(repo, outside string) error { return linkBelowJalon(repo, outside, "handoffs") },
		".jalon/handoffs/<day>": func(repo, outside string) error { return linkBelowJalon(repo, outside, "handoffs", "2026-10-12") },
		".jalon is a file": func(repo, _ string) error {
			return os.WriteFile(filepath.Join(repo, ".jalon"), []byte("x"), 0o644)
		},
	}
	for name, setup := range tests {
		t.Run(name, func(t *testing.T) {
			_, cfg := hookState(t, "s1", 300_000)
			repo, outside := gitRepo(t), t.TempDir()
			if err := setup(repo, outside); err != nil {
				t.Fatal(err)
			}
			if got := runPrompt(t, cfg, hookInput("s1", repo)); !strings.Contains(got, "additionalContext") {
				t.Errorf("output = %q, want the advice anyway", got)
			}
			if entries, _ := os.ReadDir(outside); len(entries) != 0 {
				t.Errorf("%d entries were created outside the project", len(entries))
			}
		})
	}
}

// linkBelowJalon makes .jalon/<dirs...> a symlink to outside, creating the
// real folders above it.
func linkBelowJalon(repo, outside string, dirs ...string) error {
	parent := filepath.Join(append([]string{repo, ".jalon"}, dirs[:len(dirs)-1]...)...)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	return os.Symlink(outside, filepath.Join(parent, dirs[len(dirs)-1]))
}

func TestHookNeverBlocksThePrompt(t *testing.T) {
	_, cfg := hookState(t, "s1", 300_000)
	tests := map[string]struct{ cfg, stdin string }{
		"transcript is missing":      {cfg, hookInput("other", t.TempDir())},
		"no transcript in the input": {cfg, `{"session_id":"s1","cwd":"/"}`},
		"unsafe session":             {cfg, hookInput("../s1", t.TempDir())},
		"input is not JSON":          {cfg, "nope"},
		"no session":                 {cfg, `{"cwd":"/"}`},
		"config does not parse":      {configWith(t, "listen: [\n"), hookInput("s1", t.TempDir())},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if got := runPrompt(t, tt.cfg, tt.stdin); got != "" {
				t.Errorf("output = %q, want nothing", got)
			}
		})
	}
}

func TestHookIsSilentWhenTheAdvisorIsDisabled(t *testing.T) {
	dir, _ := hookState(t, "s1", 300_000)
	off := configWith(t, "context:\n  enabled: false\n  advise_tokens: 200000\n  advise_step_tokens: 150000\n  stale_after_turns: 5\n")
	repo := gitRepo(t)
	if got := runPrompt(t, off, hookInput("s1", repo)); got != "" {
		t.Errorf("output = %q, want nothing", got)
	}
	if st, _ := advisor.Load(dir, "s1"); st.LastAdvised != 0 {
		t.Errorf("last advised = %d, nothing was advised", st.LastAdvised)
	}
	if _, err := os.Stat(filepath.Join(repo, ".jalon")); err == nil {
		t.Error("no .jalon folder must be created without advice")
	}
}

func TestHookDeletesOldStateFiles(t *testing.T) {
	dir, cfg := hookState(t, "s1", 100_000)
	advisor.Record(dir, "old", 100_000, hookNow.Add(-8*24*time.Hour), "", false, false)
	advisor.Record(dir, "recent", 100_000, hookNow.Add(-6*24*time.Hour), "", false, false)
	runPrompt(t, cfg, hookInput("s1", t.TempDir()))
	if _, ok := advisor.Load(dir, "old"); ok {
		t.Error("a state file older than 7 days was kept")
	}
	if _, ok := advisor.Load(dir, "recent"); !ok {
		t.Error("a recent state file was deleted")
	}
}

func TestHookRejectsUnknownSubcommand(t *testing.T) {
	for _, args := range [][]string{{"frobnicate"}, {}} {
		err := runHook(context.Background(), args, strings.NewReader(""), &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "prompt") || !strings.Contains(err.Error(), "stop") {
			t.Errorf("%v: err = %v, want a usage error naming prompt and stop", args, err)
		}
	}
	if !strings.Contains(usage, "jalon hook stop [-client name] [-config path]") {
		t.Error("the usage does not list hook stop with its flags")
	}
}

func hookInputWithPrompt(session, cwd, prompt string) string {
	b, _ := json.Marshal(map[string]string{"session_id": session, "cwd": cwd, "transcript_path": transcriptFile(session), "hook_event_name": "UserPromptSubmit", "prompt": prompt})
	return string(b)
}

func TestHookIgnoresPromptsNotWrittenByAPerson(t *testing.T) {
	dir, cfg := hookState(t, "s1", 275_000)
	repo := gitRepo(t)
	for _, prompt := range []string{
		"Another Claude session sent a message:\n<cross-session-message from=\"x\">hi</cross-session-message>",
		"[Cross-session idle notice] jalon-a1 is idle",
		"  <task-notification>\n<task-id>b1</task-id></task-notification>",
	} {
		if got := runPrompt(t, cfg, hookInputWithPrompt("s1", repo, prompt)); got != "" {
			t.Errorf("output for %.30q = %q, want nothing", prompt, got)
		}
	}
	// Nothing is written: no size, no advice, no handoff folder, no state folder.
	if _, err := os.Stat(dir); err == nil {
		t.Error("a state folder was created")
	}
	if _, err := os.Stat(filepath.Join(repo, ".jalon")); err == nil {
		t.Error("a handoff folder was created")
	}

	// The user's next message gets the advice the notices did not spend.
	got := runPrompt(t, cfg, hookInputWithPrompt("s1", repo, "ok, on continue ?"))
	var out hookOutput
	if err := json.Unmarshal([]byte(got), &out); err != nil || !strings.Contains(out.SystemMessage, "275K") {
		t.Errorf("output after the notices = %q (%v)", got, err)
	}
	if st, _ := advisor.Load(dir, "s1"); st.LastAdvised != 275_000 {
		t.Errorf("last advised = %d, want 275000", st.LastAdvised)
	}
}

func TestHookNoticeDoesNotSweepOrRecordAfterAnAdvice(t *testing.T) {
	dir, cfg := hookState(t, "s1", 275_000)
	repo := gitRepo(t)
	runPrompt(t, cfg, hookInputWithPrompt("s1", repo, "first"))
	before, _ := os.ReadFile(filepath.Join(dir, "s1.json"))
	appendTranscript(t, "s1", assistantLine(120_000))
	runPrompt(t, cfg, hookInputWithPrompt("s1", repo, "[Cross-session idle notice] x"))
	after, _ := os.ReadFile(filepath.Join(dir, "s1.json"))
	if string(before) != string(after) {
		t.Errorf("a notice changed the state:\n%s\n%s", before, after)
	}
}

func TestUnknownClientIsSilentAndSaysWhy(t *testing.T) {
	_, cfg := hookState(t, "s1", 275_000)
	var errBuf bytes.Buffer
	old := stderr
	stderr = &errBuf
	defer func() { stderr = old }()

	var out bytes.Buffer
	args := []string{"-client", "nope", "-config", cfg}
	if err := runPromptHook(context.Background(), args, strings.NewReader(hookInput("s1", t.TempDir())), &out, hookNow); err != nil || out.Len() != 0 {
		t.Errorf("hook: err=%v output=%q, want silence", err, out.String())
	}
	if !strings.Contains(errBuf.String(), `unknown client "nope"`) || !strings.Contains(errBuf.String(), "claude-code") {
		t.Errorf("stderr = %q", errBuf.String())
	}
	if _, ok := advisor.Load(filepath.Join(os.Getenv("HOME"), ".jalon", "sessions"), "s1"); ok {
		t.Error("an unknown client wrote a state file")
	}

	errBuf.Reset()
	if err := runStatusline(context.Background(), []string{"-client", "nope"}, strings.NewReader(statusInput("s1", 230_000)), &out); err != nil || out.Len() != 0 {
		t.Errorf("statusline: err=%v output=%q, want silence", err, out.String())
	}
	if !strings.Contains(errBuf.String(), `unknown client "nope"`) {
		t.Errorf("stderr = %q", errBuf.String())
	}
}

func TestClientFlagNamesTheDefaultClient(t *testing.T) {
	_, cfg := hookState(t, "s1", 212_000)
	var out bytes.Buffer
	args := []string{"--client", "claude-code", "-config", cfg}
	if err := runPromptHook(context.Background(), args, strings.NewReader(hookInput("s1", t.TempDir())), &out, hookNow); err != nil || !strings.Contains(out.String(), "212K") {
		t.Errorf("err=%v output=%q", err, out.String())
	}
	out.Reset()
	if got := runStatus(t, configWith(t, ""), statusInput("s1", 120_000)); got != "jalon ▰▱▱ 120K\n" {
		t.Errorf("default client status line = %q", got)
	}
}

func TestCacheLifetime(t *testing.T) {
	for d, want := range map[time.Duration]string{5 * time.Minute: "5 minutes", time.Hour: "an hour", 2 * time.Hour: "2 hours"} {
		if got := cacheLifetime(d); got != want {
			t.Errorf("cacheLifetime(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestNewThreadIDDropsBiasedBytes(t *testing.T) {
	src := append(bytes.Repeat([]byte{252, 255}, 8), []byte{0, 9, 10, 35, 36, 71, 251, 1, 2, 3, 4, 5, 6, 7, 8, 9}...)
	got, err := newThreadID(bytes.NewReader(src))
	if err != nil || got != "09az0zz1" {
		t.Errorf("id = %q, %v, want 09az0zz1", got, err)
	}
	if _, err := newThreadID(bytes.NewReader([]byte{1, 2})); err == nil {
		t.Error("a short source gave no error")
	}
}

// adviseAt submits one prompt for session, whose transcript holds size tokens,
// at time now, and returns the instruction given to the model ("" for none).
func adviseAt(t *testing.T, cfg, session, cwd, text string, size int, now time.Time) string {
	t.Helper()
	if _, err := os.Stat(transcriptFile(session)); err != nil {
		appendTranscript(t, session, typedPrompt("p0"), assistantLine(startSize))
	}
	appendTranscript(t, session, assistantLine(size))
	var out bytes.Buffer
	if err := runPromptHook(context.Background(), []string{"-config", cfg}, strings.NewReader(hookInputText(session, cwd, text)), &out, now); err != nil {
		t.Fatal(err)
	}
	if out.Len() == 0 {
		return ""
	}
	var o hookOutput
	if err := json.Unmarshal(out.Bytes(), &o); err != nil {
		t.Fatal(err)
	}
	return o.HookSpecificOutput.AdditionalContext
}

// writeHandoff creates a handoff file in the repository's handoff folder.
func writeHandoff(t *testing.T, repo, name string) string {
	t.Helper()
	path := filepath.Join(repo, ".jalon", "handoffs", name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("# Handoff\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestHookThreadsHandoffs(t *testing.T) {
	const parent = "2026-10-09/1358-r4sefxw4-advisor.md"
	nameOf := regexp.MustCompile(`handoffs/(\d{4}-\d{2}-\d{2}/\d{4})-([0-9a-z]{8})-<short-slug>\.md`)
	thread := func(t *testing.T, ctxt string) (stamp, id string) {
		t.Helper()
		m := nameOf.FindStringSubmatch(ctxt)
		if m == nil {
			t.Fatalf("no handoff name in %q", ctxt)
		}
		return m[1], m[2]
	}

	t.Run("first handoff of a thread", func(t *testing.T) {
		dir := useHome(t)
		repo, cfg := gitRepo(t), configWith(t, thresholdsConfig)
		ctxt := adviseAt(t, cfg, "s1", repo, "hi", 212_000, hookNow)
		stamp, id := thread(t, ctxt)
		if stamp != "2026-10-12/0900" || strings.Contains(ctxt, "Follows:") || !strings.Contains(ctxt, `Its first line is "Session: s1".`) {
			t.Errorf("instruction = %q", ctxt)
		}
		if fi, err := os.Stat(filepath.Join(repo, ".jalon", "handoffs")); err != nil || !fi.IsDir() {
			t.Errorf("handoff folder: %v", err)
		}
		if st, _ := advisor.Load(dir, "s1"); st.Thread != id || st.Proposed != "2026-10-12/0900-"+id || st.Parent != "" {
			t.Errorf("state = %+v", st)
		}
	})

	t.Run("resume after a clear", func(t *testing.T) {
		useHome(t)
		repo, cfg := gitRepo(t), configWith(t, thresholdsConfig)
		path := writeHandoff(t, repo, parent)
		ctxt := adviseAt(t, cfg, "s2", repo, "@"+path+" resume from it", 212_000, hookNow)
		if _, id := thread(t, ctxt); id != "r4sefxw4" ||
			!strings.Contains(ctxt, `Its first lines are "Follows: `+parent+`" and "Session: s2".`) {
			t.Errorf("instruction = %q", ctxt)
		}
	})

	t.Run("resume with the skill", func(t *testing.T) {
		useHome(t)
		repo, cfg := gitRepo(t), configWith(t, thresholdsConfig)
		path := writeHandoff(t, repo, parent)
		ctxt := adviseAt(t, cfg, "s2", repo, "/jalon-resume "+path, 212_000, hookNow)
		if _, id := thread(t, ctxt); id != "r4sefxw4" || !strings.Contains(ctxt, `"Follows: `+parent+`"`) {
			t.Errorf("instruction = %q", ctxt)
		}
	})

	t.Run("resume below the threshold, advice later", func(t *testing.T) {
		useHome(t)
		repo, cfg := gitRepo(t), configWith(t, thresholdsConfig)
		path := writeHandoff(t, repo, parent)
		if got := adviseAt(t, cfg, "s2", repo, "@"+path+" resume", 20_000, hookNow); got != "" {
			t.Fatalf("advice below the threshold: %q", got)
		}
		ctxt := adviseAt(t, cfg, "s2", repo, "go on", 212_000, hookNow)
		if _, id := thread(t, ctxt); id != "r4sefxw4" || !strings.Contains(ctxt, "Follows: "+parent) {
			t.Errorf("instruction = %q", ctxt)
		}
	})

	t.Run("resume from a flat handoff with a thread", func(t *testing.T) {
		useHome(t)
		repo, cfg := gitRepo(t), configWith(t, thresholdsConfig)
		const flat = "2026-10-10-0847-4c7vifcm-parser-refactor.md"
		path := writeHandoff(t, repo, flat)
		ctxt := adviseAt(t, cfg, "s2", repo, "@"+path+" reprends", 212_000, hookNow)
		if stamp, id := thread(t, ctxt); stamp != "2026-10-12/0900" || id != "4c7vifcm" || !strings.Contains(ctxt, `"Follows: `+flat+`"`) {
			t.Errorf("instruction = %q", ctxt)
		}
	})

	t.Run("resume from a handoff without a thread", func(t *testing.T) {
		dir := useHome(t)
		repo, cfg := gitRepo(t), configWith(t, thresholdsConfig)
		// A handoff without a thread starts a new one at the next advice.
		const old = "2026-10-09-notes.md"
		path := writeHandoff(t, repo, old)
		adviseAt(t, cfg, "s2", repo, "@"+path+" reprends", 20_000, hookNow)
		if st, _ := advisor.Load(dir, "s2"); st.Thread != "" || st.Parent != old {
			t.Errorf("state = %+v, want the parent without a thread", st)
		}
		ctxt := adviseAt(t, cfg, "s2", repo, "go on", 212_000, hookNow)
		if _, id := thread(t, ctxt); id == "" || id == "r4sefxw4" || !strings.Contains(ctxt, `"Follows: `+old+`"`) {
			t.Errorf("instruction = %q", ctxt)
		}
	})

	t.Run("handoff path quoted later in a session", func(t *testing.T) {
		dir := useHome(t)
		repo, cfg := gitRepo(t), configWith(t, thresholdsConfig)
		path := writeHandoff(t, repo, parent)
		other := writeHandoff(t, repo, "2026-10-10/0857-g20vobbs-positioning.md")
		adviseAt(t, cfg, "s2", repo, "@"+path+" resume", 20_000, hookNow)
		adviseAt(t, cfg, "s2", repo, "compare with @"+other, 25_000, hookNow)
		if st, _ := advisor.Load(dir, "s2"); st.Parent != parent || st.Thread != "r4sefxw4" {
			t.Errorf("state = %+v, want the first resume kept", st)
		}
	})

	t.Run("later path in a session that did not start with one", func(t *testing.T) {
		dir := useHome(t)
		repo, cfg := gitRepo(t), configWith(t, thresholdsConfig)
		adviseAt(t, cfg, "s2", repo, "hi", 20_000, hookNow)
		adviseAt(t, cfg, "s2", repo, "@"+writeHandoff(t, repo, parent), 25_000, hookNow)
		if st, _ := advisor.Load(dir, "s2"); st.Parent != "" || st.Thread != "" {
			t.Errorf("state = %+v, want no handoff", st)
		}
	})

	t.Run("message from another session before the first prompt", func(t *testing.T) {
		dir := useHome(t)
		repo, cfg := gitRepo(t), configWith(t, thresholdsConfig)
		path := writeHandoff(t, repo, parent)
		peer := "Another Claude session sent a message:\n<cross-session-message from=\"x\">hi</cross-session-message>"
		if got := adviseAt(t, cfg, "s2", repo, peer, 20_000, hookNow); got != "" {
			t.Fatalf("output for the message = %q", got)
		}
		adviseAt(t, cfg, "s2", repo, "@"+path+" resume", 20_000, hookNow)
		if st, _ := advisor.Load(dir, "s2"); st.Parent != parent || st.Thread != "r4sefxw4" {
			t.Errorf("state = %+v, want the resume read", st)
		}
	})

	t.Run("second handoff in the same session", func(t *testing.T) {
		useHome(t)
		repo, cfg := gitRepo(t), configWith(t, thresholdsConfig)
		first := adviseAt(t, cfg, "s1", repo, "hi", 212_000, hookNow)
		stamp, id := thread(t, first)
		written := stamp + "-" + id + "-advisor.md"
		writeHandoff(t, repo, written)
		later := hookNow.Add(8 * time.Hour)
		ctxt := adviseAt(t, cfg, "s1", repo, "hi", 365_000, later)
		stamp2, id2 := thread(t, ctxt)
		if stamp2 != "2026-10-12/1700" || id2 != id || !strings.Contains(ctxt, `"Follows: `+written+`"`) {
			t.Errorf("instruction = %q", ctxt)
		}
	})

	t.Run("second handoff after a flat parent", func(t *testing.T) {
		dir := useHome(t)
		repo, cfg := gitRepo(t), configWith(t, thresholdsConfig)
		adviseAt(t, cfg, "s1", repo, "hi", 20_000, hookNow)
		if err := advisor.SetHandoff(dir, "s1", "", "r4sefxw4", "2026-10-09-1358-r4sefxw4"); err != nil {
			t.Fatal(err)
		}
		const flat = "2026-10-09-1358-r4sefxw4-advisor.md"
		writeHandoff(t, repo, flat)
		ctxt := adviseAt(t, cfg, "s1", repo, "hi", 212_000, hookNow)
		if _, id := thread(t, ctxt); id != "r4sefxw4" || !strings.Contains(ctxt, `"Follows: `+flat+`"`) {
			t.Errorf("instruction = %q", ctxt)
		}
	})

	t.Run("no handoff written from the last advice", func(t *testing.T) {
		useHome(t)
		repo, cfg := gitRepo(t), configWith(t, thresholdsConfig)
		_, id := thread(t, adviseAt(t, cfg, "s1", repo, "hi", 212_000, hookNow))
		ctxt := adviseAt(t, cfg, "s1", repo, "hi", 365_000, hookNow.Add(time.Hour))
		if _, id2 := thread(t, ctxt); id2 != id || strings.Contains(ctxt, "Follows:") {
			t.Errorf("instruction = %q", ctxt)
		}
	})

	t.Run("thread split", func(t *testing.T) {
		useHome(t)
		repo, cfg := gitRepo(t), configWith(t, thresholdsConfig)
		path := writeHandoff(t, repo, parent)
		for _, s := range []string{"s2", "s3"} {
			ctxt := adviseAt(t, cfg, s, repo, "@"+path+" resume", 212_000, hookNow)
			if _, id := thread(t, ctxt); id != "r4sefxw4" || !strings.Contains(ctxt, `"Follows: `+parent+`"`) {
				t.Errorf("%s: instruction = %q", s, ctxt)
			}
		}
	})

	t.Run("paths that are not a handoff of this project", func(t *testing.T) {
		dir := useHome(t)
		repo, other, cfg := gitRepo(t), gitRepo(t), configWith(t, thresholdsConfig)
		writeHandoff(t, other, parent)
		for _, text := range []string{
			"@" + filepath.Join(repo, ".jalon", "handoffs", "missing.md"),
			"@" + filepath.Join(repo, ".jalon", "handoffs", "2026-10-09", "missing.md"),
			"@" + filepath.Join(other, ".jalon", "handoffs", parent),
			"@" + filepath.Join(repo, ".jalon", "handoffs", ".md"),
		} {
			adviseAt(t, cfg, "s2", repo, text, 20_000, hookNow)
		}
		if st, _ := advisor.Load(dir, "s2"); st.Parent != "" || st.Thread != "" || st.Proposed != "" {
			t.Errorf("state = %+v, want no handoff", st)
		}
	})

	t.Run("several paths: the last one", func(t *testing.T) {
		dir := useHome(t)
		repo, cfg := gitRepo(t), configWith(t, thresholdsConfig)
		a := writeHandoff(t, repo, "2026-10-09-1358-aaaaaaaa-a.md")
		b := writeHandoff(t, repo, "2026-10-09/1400-bbbbbbbb-b.md")
		adviseAt(t, cfg, "s2", repo, "@"+a+", @"+b+" compare", 20_000, hookNow)
		if st, _ := advisor.Load(dir, "s2"); st.Parent != "2026-10-09/1400-bbbbbbbb-b.md" || st.Thread != "bbbbbbbb" {
			t.Errorf("state = %+v", st)
		}
	})
}

func TestThreadOf(t *testing.T) {
	for name, want := range map[string]string{
		"2026-10-10/0847-4c7vifcm-impl.md":     "4c7vifcm",
		"2026-10-10-0847-4c7vifcm-impl.md":     "4c7vifcm",
		"2026-10-09-notes.md":                  "",
		"2026-10-10/notes.md":                  "",
		"2026-10-10/0847-4c7vifcm-impl.md.bak": "",
	} {
		if got := threadOf(name); got != want {
			t.Errorf("threadOf(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestHookKeepsTheFloorOfTheSession(t *testing.T) {
	dir, cfg := hookState(t, "s1", 120_000)
	repo := gitRepo(t)
	runPrompt(t, cfg, hookInput("s1", repo))
	if st, _ := advisor.Load(dir, "s1"); st.Floor != startSize {
		t.Fatalf("floor = %d, want %d from the head of the transcript", st.Floor, startSize)
	}
	// Once kept, it is not read again: a state that holds another floor keeps it.
	if err := advisor.SetFloor(dir, "s1", 70_000); err != nil {
		t.Fatal(err)
	}
	runPrompt(t, cfg, hookInput("s1", repo))
	if st, _ := advisor.Load(dir, "s1"); st.Floor != 70_000 {
		t.Errorf("floor = %d, want the kept 70000", st.Floor)
	}
}

func TestHookTriesTheFloorAgainWhenTheTranscriptHasNone(t *testing.T) {
	dir := useHome(t)
	cfg := configWith(t, "")
	repo := gitRepo(t)
	// A size from a compaction boundary, and no assistant entry to give a floor.
	appendTranscript(t, "s1", `{"type":"system","subtype":"compact_boundary","compactMetadata":{"postTokens":15000}}`+"\n")
	runPrompt(t, cfg, hookInput("s1", repo))
	if st, ok := advisor.Load(dir, "s1"); !ok || st.Floor != 0 {
		t.Fatalf("state = %+v, %v; want the size and no floor", st, ok)
	}
	appendTranscript(t, "s1", assistantLine(40_000))
	runPrompt(t, cfg, hookInput("s1", repo))
	if st, _ := advisor.Load(dir, "s1"); st.Floor != 40_000 {
		t.Errorf("floor = %d, want 40000 on the next prompt", st.Floor)
	}
}

// promptInput is a prompt hook input with a prompt ID.
func promptInput(session, promptID, cwd string) string {
	b, _ := json.Marshal(map[string]string{"session_id": session, "prompt_id": promptID, "cwd": cwd, "transcript_path": transcriptFile(session), "hook_event_name": "UserPromptSubmit", "prompt": "hi"})
	return string(b)
}

// stopInput is a stop hook input shaped as Claude Code's, read on 2026-10-12.
func stopInput(session, promptID, cwd, last string, active bool) string {
	in := map[string]any{"session_id": session, "transcript_path": transcriptFile(session), "cwd": cwd, "hook_event_name": "Stop",
		"stop_hook_active": active, "last_assistant_message": last, "permission_mode": "default", "effort": "high"}
	if promptID != "" {
		in["prompt_id"] = promptID
	}
	b, _ := json.Marshal(in)
	return string(b)
}

func runPromptAt(t *testing.T, configPath, stdin string, now time.Time) string {
	t.Helper()
	var out bytes.Buffer
	if err := runPromptHook(context.Background(), []string{"-config", configPath}, strings.NewReader(stdin), &out, now); err != nil {
		t.Fatalf("hook: %v", err)
	}
	return out.String()
}

func runStop(t *testing.T, configPath, stdin string) string {
	t.Helper()
	var out bytes.Buffer
	if err := runStopHook(context.Background(), []string{"-config", configPath}, strings.NewReader(stdin), &out, hookNow); err != nil {
		t.Fatalf("stop hook: %v", err)
	}
	return out.String()
}

type stopOutput struct {
	HookSpecificOutput struct {
		HookEventName     string `json:"hookEventName"`
		AdditionalContext string `json:"additionalContext"`
	} `json:"hookSpecificOutput"`
	SystemMessage *string `json:"systemMessage"`
	// Reason is the additional context, which makes the model go on.
	Reason string `json:"-"`
}

func parseStop(t *testing.T, raw string) stopOutput {
	t.Helper()
	var out stopOutput
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, raw)
	}
	if out.HookSpecificOutput.HookEventName != "Stop" {
		t.Errorf("hookEventName = %q, want Stop", out.HookSpecificOutput.HookEventName)
	}
	out.Reason = out.HookSpecificOutput.AdditionalContext
	return out
}

func TestPromptHookRecordsThePromptIDs(t *testing.T) {
	t.Run("threshold crossed", func(t *testing.T) {
		dir, cfg := hookState(t, "s1", 210_000)
		if runPrompt(t, cfg, promptInput("s1", "p1", gitRepo(t))) == "" {
			t.Fatal("no advice")
		}
		if st, _ := advisor.Load(dir, "s1"); st.LastAdvised != 210_000 || st.Prompt != "p1" || st.AdvisedPrompt != "p1" {
			t.Errorf("state = %+v, want last advised 210000, prompt and advised prompt p1", st)
		}
	})
	t.Run("below the threshold", func(t *testing.T) {
		dir, cfg := hookState(t, "s1", 120_000)
		if got := runPrompt(t, cfg, promptInput("s1", "p2", gitRepo(t))); got != "" {
			t.Fatalf("output = %q", got)
		}
		if st, _ := advisor.Load(dir, "s1"); st.Prompt != "p2" || st.AdvisedPrompt != "" {
			t.Errorf("state = %+v, want prompt p2 and no advised prompt", st)
		}
	})
	t.Run("first prompt, no size yet", func(t *testing.T) {
		dir := useHome(t)
		if got := runPrompt(t, configWith(t, thresholdsConfig), promptInput("s1", "p1", gitRepo(t))); got != "" {
			t.Fatalf("output = %q", got)
		}
		if st, _ := advisor.Load(dir, "s1"); st.Prompt != "p1" || st.Size != 0 {
			t.Errorf("state = %+v, want prompt p1 and no size", st)
		}
	})
	t.Run("no size keeps the size and the advice", func(t *testing.T) {
		dir, cfg := hookState(t, "s1", 210_000)
		if runPrompt(t, cfg, promptInput("s1", "p1", gitRepo(t))) == "" {
			t.Fatal("no advice")
		}
		// A compaction that gives no size: the next size decides the step reset.
		appendTranscript(t, "s1", `{"type":"system","subtype":"compact_boundary","compactMetadata":{"trigger":"auto"}}`+"\n")
		runPrompt(t, cfg, promptInput("s1", "p2", gitRepo(t)))
		if st, _ := advisor.Load(dir, "s1"); st.Prompt != "p2" || st.Size != 210_000 || st.LastAdvised != 210_000 {
			t.Errorf("state = %+v, want prompt p2, size and last advised 210000", st)
		}
	})
	t.Run("input without a prompt ID", func(t *testing.T) {
		dir, cfg := hookState(t, "s1", 210_000)
		if runPrompt(t, cfg, hookInput("s1", gitRepo(t))) == "" {
			t.Fatal("no advice")
		}
		if b, _ := os.ReadFile(filepath.Join(dir, "s1.json")); strings.Contains(string(b), "prompt") {
			t.Errorf("state file = %s, want no prompt ID", b)
		}
	})
}

// advisedAt1748 has the prompt hook advise at prompt p1, at 274K tokens and
// 17:48, as on 2026-10-12, and returns the repository, the config and the
// proposed handoff name prefix.
func advisedAt1748(t *testing.T) (repo, cfg, prefix string) {
	t.Helper()
	dir, cfg := hookState(t, "s1", 274_000)
	repo = gitRepo(t)
	if runPromptAt(t, cfg, promptInput("s1", "p1", repo), time.Date(2026, 10, 12, 17, 48, 0, 0, time.UTC)) == "" {
		t.Fatal("no advice")
	}
	appendTranscript(t, "s1", typedPrompt("p1"), assistantLine(275_000))
	st, _ := advisor.Load(dir, "s1")
	if !strings.HasPrefix(st.Proposed, "2026-10-12/1748-") {
		t.Fatalf("proposed = %q", st.Proposed)
	}
	return repo, cfg, st.Proposed
}

func TestStopHookSectionGiven(t *testing.T) {
	repo, cfg, _ := advisedAt1748(t)
	home := os.Getenv("HOME")
	before := snapshot(t, home)
	if got := runStop(t, cfg, stopInput("s1", "p1", repo, "Voilà.\n\n> **Jalon** — Compact: …", false)); got != "" {
		t.Errorf("output = %q, want nothing", got)
	}
	if after := snapshot(t, home); after != before {
		t.Errorf("the stop hook wrote:\nbefore %s\nafter  %s", before, after)
	}
}

func TestStopHookSectionMissing(t *testing.T) {
	repo, cfg, prefix := advisedAt1748(t)
	state := filepath.Join(os.Getenv("HOME"), ".jalon", "sessions", "s1.json")
	before, _ := os.ReadFile(state)
	out := parseStop(t, runStop(t, cfg, stopInput("s1", "p1", repo, "Le fichier de reprise est écrit.", false)))
	proposed := filepath.Join(repo, ".jalon", "handoffs", prefix) + "-<short-slug>.md"
	if !strings.HasPrefix(out.Reason, "Jalon: reminder, context at 274K tokens: ") ||
		!strings.Contains(out.Reason, "Do not repeat your answer") ||
		// The section comes before the file, as the instruction of the turn said.
		!strings.Contains(out.Reason, "Add now, before any file you write, that section") ||
		!strings.Contains(out.Reason, "a handoff written to "+proposed) ||
		!strings.Contains(out.Reason, "starting with **Jalon** —") ||
		// Short: the terminal prints it, and the body was given at the start of the turn.
		strings.Count(out.Reason, "\n") > 2 || strings.Contains(out.Reason, "first words are") ||
		strings.Contains(out.Reason, "already written") || strings.Contains(out.Reason, "{") {
		t.Errorf("reason = %q", out.Reason)
	}
	// The notice was shown at the start of the turn.
	if out.SystemMessage != nil {
		t.Errorf("systemMessage = %q, want none", *out.SystemMessage)
	}
	// Only the reminded turn is recorded, which bounds the reminder to one.
	if after, _ := os.ReadFile(state); strings.Replace(string(after), `,"reminded_prompt":"p1"`, "", 1) != string(before) {
		t.Errorf("state changed:\n%s\n%s", before, after)
	}
	unremind := func(t *testing.T) {
		if err := os.WriteFile(state, before, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("handoff written", func(t *testing.T) {
		unremind(t)
		written := writeHandoff(t, repo, prefix+"-alpha-review-2.md")
		out := parseStop(t, runStop(t, cfg, stopInput("s1", "p1", repo, "Le fichier de reprise est écrit.", false)))
		if !strings.HasPrefix(out.Reason, "Jalon: reminder") ||
			!strings.Contains(out.Reason, "The handoff "+written+" is already written: do not write another file") {
			t.Errorf("reason = %q", out.Reason)
		}
	})

	// The model wrote the handoff and gave its lines to copy without the
	// blockquote: a reminder would make it give the same lines again.
	t.Run("handoff written and its lines given", func(t *testing.T) {
		unremind(t)
		written := writeHandoff(t, repo, prefix+"-alpha-review-3.md")
		last := "Handoff à jour.\n\n```\n/clear\n/jalon-resume " + written + "\n```"
		if got := runStop(t, cfg, stopInput("s1", "p1", repo, last, false)); got != "" {
			t.Errorf("output = %q, want nothing", got)
		}
		// Another handoff's path is not the lines for this one.
		other := filepath.Join(repo, ".jalon", "handoffs", "2026-10-01", "0900-aaaaaaaa-old.md")
		out := parseStop(t, runStop(t, cfg, stopInput("s1", "p1", repo, "Voir "+other, false)))
		if !strings.HasPrefix(out.Reason, reminderPrefix) {
			t.Errorf("reason = %q, want a reminder", out.Reason)
		}
	})
}

// The model gives the section, then writes the handoff the section recommends,
// so the turn's last message no longer holds it. Reminding then would show the
// user a second section for an advice they have already seen.
func TestStopHookNoReminderWhenTheSectionCameBeforeTheFile(t *testing.T) {
	repo, cfg, prefix := advisedAt1748(t)
	appendTranscript(t, "s1", sectionLine(), assistantLine(276_000))
	writeHandoff(t, repo, prefix+"-alpha-review-2.md")
	if got := runStop(t, cfg, stopInput("s1", "p1", repo, "Le fichier de reprise est écrit.", false)); got != "" {
		t.Errorf("output = %q, want nothing", got)
	}
}

// A reply that names Jalon in bold is not the section the advice asked for.
func TestStopHookRemindsWhenTheReplyOnlyNamesJalonInBold(t *testing.T) {
	repo, cfg, _ := advisedAt1748(t)
	out := parseStop(t, runStop(t, cfg, stopInput("s1", "p1", repo, "La fonction **Jalon** est corrigée.", false)))
	if !strings.HasPrefix(out.Reason, reminderPrefix) {
		t.Errorf("reason = %q, want a reminder", out.Reason)
	}
}

// Task 1.6: the reminder is the fallback for a turn that gave no section at all.
func TestStopHookRemindsWhenNoMessageOfTheTurnGaveTheSection(t *testing.T) {
	repo, cfg, _ := advisedAt1748(t)
	appendTranscript(t, "s1", assistantLine(276_000), assistantLine(277_000))
	out := parseStop(t, runStop(t, cfg, stopInput("s1", "p1", repo, "Le fichier de reprise est écrit.", false)))
	if !strings.HasPrefix(out.Reason, reminderPrefix) {
		t.Errorf("reason = %q, want a reminder", out.Reason)
	}
}

func TestPromptHookAsksToKeepTheHandoffUpToDate(t *testing.T) {
	t.Run("handoff not written", func(t *testing.T) {
		repo, cfg, _ := advisedAt1748(t)
		if got := runPrompt(t, cfg, promptInput("s1", "p2", repo)); got != "" {
			t.Errorf("output = %q, want nothing", got)
		}
	})
	t.Run("handoff written", func(t *testing.T) {
		repo, cfg, prefix := advisedAt1748(t)
		written := writeHandoff(t, repo, prefix+"-alpha-review-2.md")
		var out struct {
			SystemMessage *string `json:"systemMessage"`
			Hook          struct {
				Context string `json:"additionalContext"`
			} `json:"hookSpecificOutput"`
		}
		if err := json.Unmarshal([]byte(runPrompt(t, cfg, promptInput("s1", "p2", repo))), &out); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(out.Hook.Context, "Jalon: the handoff "+written+" was written") ||
			!strings.Contains(out.Hook.Context, "update it with a short edit") || strings.Contains(out.Hook.Context, "{") {
			t.Errorf("context = %q", out.Hook.Context)
		}
		// The user sees nothing: the note is for the model.
		if out.SystemMessage != nil {
			t.Errorf("systemMessage = %q, want none", *out.SystemMessage)
		}
	})
	t.Run("after a compaction", func(t *testing.T) {
		repo, cfg, prefix := advisedAt1748(t)
		writeHandoff(t, repo, prefix+"-alpha-review-2.md")
		appendTranscript(t, "s1", `{"type":"system","subtype":"compact_boundary","compactMetadata":{"trigger":"manual","postTokens":22000}}`+"\n")
		if got := runPrompt(t, cfg, promptInput("s1", "p2", repo)); got != "" {
			t.Errorf("output = %q, want nothing", got)
		}
	})
}

func TestStopHookNoReminderAfterACompaction(t *testing.T) {
	repo, cfg, _ := advisedAt1748(t)
	// Claude Code compacted during the turn: the advice is moot.
	appendTranscript(t, "s1", `{"type":"system","subtype":"compact_boundary","compactMetadata":{"trigger":"auto","postTokens":22000}}`+"\n", assistantLine(30_000))
	if got := runStop(t, cfg, stopInput("s1", "p1", repo, "Le fichier de reprise est écrit.", false)); got != "" {
		t.Errorf("output = %q, want nothing", got)
	}
}

// The work of the turn regrew the context past half of what was advised: the
// size test alone no longer sees the compaction, and the reminder would ask
// for a section about a context that is gone.
func TestStopHookNoReminderAfterACompactionTheWorkRegrewFrom(t *testing.T) {
	repo, cfg, _ := advisedAt1748(t)
	appendTranscript(t, "s1", `{"type":"system","subtype":"compact_boundary","compactMetadata":{"trigger":"manual","postTokens":90000}}`+"\n", assistantLine(150_000))
	if got := runStop(t, cfg, stopInput("s1", "p1", repo, "Le fichier de reprise est écrit.", false)); got != "" {
		t.Errorf("output = %q, want nothing", got)
	}
}

func TestStopHookCrossedDuringTheTurn(t *testing.T) {
	dir := useHome(t)
	cfg := configWith(t, "context:\n  advise_tokens: 200000\n  advise_step_tokens: 150000\n")
	repo := gitRepo(t)
	appendTranscript(t, "s1", typedPrompt("p1"), assistantLine(67_000), assistantLine(150_000))
	if got := runPrompt(t, cfg, promptInput("s1", "p2", repo)); got != "" {
		t.Fatalf("prompt hook output = %q, want nothing", got)
	}
	appendTranscript(t, "s1", typedPrompt("p2"), assistantLine(296_000))
	out := parseStop(t, runStop(t, cfg, stopInput("s1", "p2", repo, "Done.", false)))
	if !strings.HasPrefix(out.Reason, "Jalon: context at 296K tokens.") ||
		!strings.Contains(out.Reason, "do not repeat it") ||
		!strings.Contains(out.Reason, "Give, as your next message and before any file you write, a short section written as a Markdown blockquote") ||
		!regexp.MustCompile(`Give the section first, then write\s+`+regexp.QuoteMeta(repo)+`/\.jalon/handoffs/2026-10-12/0900-[0-9a-z]{8}-<short-slug>\.md`).MatchString(out.Reason) ||
		strings.Contains(out.Reason, "{") {
		t.Errorf("reason = %q", out.Reason)
	}
	if out.SystemMessage == nil || *out.SystemMessage != "Jalon: context at 296K tokens, a reset proposal follows." {
		t.Errorf("systemMessage = %v", out.SystemMessage)
	}
	if st, _ := advisor.Load(dir, "s1"); st.LastAdvised != 296_000 || st.AdvisedPrompt != "p2" || st.Prompt != "p2" {
		t.Errorf("state = %+v, want last advised 296000 at prompt p2", st)
	}
	if _, err := os.Stat(filepath.Join(repo, ".jalon", "handoffs")); err != nil {
		t.Errorf("handoff folder: %v", err)
	}

	// The model added the section: the stop hook runs again, already active.
	if got := runStop(t, cfg, stopInput("s1", "p2", repo, "> **Jalon** — …", true)); got != "" {
		t.Errorf("second stop output = %q, want nothing", got)
	}
	// The next prompt does not repeat the advice.
	appendTranscript(t, "s1", typedPrompt("p3"), assistantLine(301_000))
	if got := runPrompt(t, cfg, promptInput("s1", "p3", repo)); got != "" {
		t.Errorf("next prompt output = %q, want nothing", got)
	}
}

// stopContextLine is the transcript entry of the context a Stop hook made the
// model go on with: Claude Code writes it once the hook blocked.
func stopContextLine(reason string) string {
	b, _ := json.Marshal(reason)
	return `{"type":"attachment","isSidechain":false,"attachment":{"type":"hook_additional_context","content":[` + string(b) +
		`],"hookName":"Stop","hookEvent":"Stop"}}` + "\n"
}

// After its own advice, the model went on to write the handoff and to answer a
// prompt queued meanwhile, and ended the turn with neither the section nor the
// lines to copy: the stop hook, already active, reminds it once.
func TestStopHookRemindsOnceAfterItsOwnAdvice(t *testing.T) {
	setUp := func(t *testing.T) (string, string, string) {
		dir := useHome(t)
		cfg := configWith(t, "context:\n  advise_tokens: 200000\n  advise_step_tokens: 150000\n")
		repo := gitRepo(t)
		appendTranscript(t, "s1", typedPrompt("p1"), assistantLine(67_000), assistantLine(150_000))
		runPrompt(t, cfg, promptInput("s1", "p2", repo))
		appendTranscript(t, "s1", typedPrompt("p2"), assistantLine(296_000))
		out := parseStop(t, runStop(t, cfg, stopInput("s1", "p2", repo, "Done.", false)))
		if !strings.HasPrefix(out.Reason, "Jalon: context at 296K tokens.") {
			t.Fatalf("first stop = %+v, want the advice", out)
		}
		appendTranscript(t, "s1", stopContextLine(out.Reason), assistantLine(300_000), assistantLine(305_000))
		return dir, repo, cfg
	}

	t.Run("reminded once", func(t *testing.T) {
		_, repo, cfg := setUp(t)
		out := parseStop(t, runStop(t, cfg, stopInput("s1", "p2", repo, "Je ne peux pas lancer ces commandes.", true)))
		if !strings.HasPrefix(out.Reason, reminderPrefix+", context at 296K tokens: ") ||
			!strings.Contains(out.Reason, "the section the advice asked for") {
			t.Fatalf("second stop = %+v, want a reminder", out)
		}
		appendTranscript(t, "s1", stopContextLine(out.Reason), assistantLine(306_000))
		if got := runStop(t, cfg, stopInput("s1", "p2", repo, "Toujours pas de section.", true)); got != "" {
			t.Errorf("third stop output = %q, want nothing: one reminder per turn", got)
		}
	})

	// A prompt queued while the model worked ran the prompt hook within the
	// turn and moved the recorded prompt on.
	t.Run("after a queued prompt", func(t *testing.T) {
		dir, repo, cfg := setUp(t)
		runPrompt(t, cfg, promptInput("s1", "p3", repo))
		if st, _ := advisor.Load(dir, "s1"); st.Prompt != "p3" || st.AdvisedPrompt != "p2" {
			t.Fatalf("state = %+v, want prompt p3, advised at p2", st)
		}
		out := parseStop(t, runStop(t, cfg, stopInput("s1", "p2", repo, "Je ne peux pas lancer ces commandes.", true)))
		if !strings.HasPrefix(out.Reason, reminderPrefix) {
			t.Errorf("stop = %+v, want a reminder", out)
		}
	})

	// The bound is the state's: a reminder the transcript records otherwise than
	// as an attachment is still not given twice.
	t.Run("reminder recorded otherwise", func(t *testing.T) {
		_, repo, cfg := setUp(t)
		out := parseStop(t, runStop(t, cfg, stopInput("s1", "p2", repo, "Je ne peux pas lancer ces commandes.", true)))
		if !strings.HasPrefix(out.Reason, reminderPrefix) {
			t.Fatalf("second stop = %+v, want a reminder", out)
		}
		b, _ := json.Marshal("Stop hook feedback:\n[jalon hook stop]: " + out.Reason)
		appendTranscript(t, "s1", `{"type":"user","isMeta":true,"isSidechain":false,"message":{"role":"user","content":`+string(b)+`}}`+"\n", assistantLine(306_000))
		if got := runStop(t, cfg, stopInput("s1", "p2", repo, "Toujours pas de section.", true)); got != "" {
			t.Errorf("third stop output = %q, want nothing: one reminder per turn", got)
		}
	})

	// The compaction came before the queued prompt, which the compaction search
	// must not stop at.
	t.Run("compacted before a queued prompt", func(t *testing.T) {
		_, repo, cfg := setUp(t)
		appendTranscript(t, "s1", `{"type":"system","subtype":"compact_boundary","compactMetadata":{"trigger":"auto","postTokens":90000}}`+"\n")
		runPrompt(t, cfg, promptInput("s1", "p3", repo))
		appendTranscript(t, "s1", typedPrompt("p3"), assistantLine(160_000))
		if got := runStop(t, cfg, stopInput("s1", "p2", repo, "Je ne peux pas lancer ces commandes.", true)); got != "" {
			t.Errorf("output = %q, want nothing", got)
		}
	})

	t.Run("lines to copy given", func(t *testing.T) {
		dir, repo, cfg := setUp(t)
		st, _ := advisor.Load(dir, "s1")
		written := writeHandoff(t, repo, st.Proposed+"-dbt-backfill.md")
		last := "```\n/clear\n/jalon-resume " + written + "\n```"
		if got := runStop(t, cfg, stopInput("s1", "p2", repo, last, true)); got != "" {
			t.Errorf("output = %q, want nothing", got)
		}
	})

	t.Run("section given", func(t *testing.T) {
		_, repo, cfg := setUp(t)
		appendTranscript(t, "s1", sectionLine(), assistantLine(307_000))
		if got := runStop(t, cfg, stopInput("s1", "p2", repo, "Le fichier de reprise est écrit.", true)); got != "" {
			t.Errorf("output = %q, want nothing", got)
		}
	})
}

// The section lands in seconds, the handoff file takes about two minutes: a
// user who types during the write must already have seen the advice.
func TestStopHookAsksForTheSectionBeforeTheFile(t *testing.T) {
	useHome(t)
	cfg := configWith(t, "context:\n  advise_tokens: 200000\n  advise_step_tokens: 150000\n")
	repo := gitRepo(t)
	appendTranscript(t, "s1", typedPrompt("p1"), assistantLine(67_000), assistantLine(150_000))
	if got := runPrompt(t, cfg, promptInput("s1", "p2", repo)); got != "" {
		t.Fatalf("prompt hook output = %q, want nothing", got)
	}
	appendTranscript(t, "s1", typedPrompt("p2"), assistantLine(296_000))
	out := parseStop(t, runStop(t, cfg, stopInput("s1", "p2", repo, "Done.", false)))
	section := strings.Index(out.Reason, "as your next message and before any file you write")
	file := strings.Index(out.Reason, "then write")
	if section < 0 || file < 0 || section > file {
		t.Errorf("reason does not ask for the section before the file: %q", out.Reason)
	}
}

func TestStopHookCrossingWithASectionAlreadyGiven(t *testing.T) {
	dir := useHome(t)
	cfg := configWith(t, "context:\n  advise_tokens: 200000\n  advise_step_tokens: 150000\n")
	repo := gitRepo(t)
	// Two sessions whose turn p2 crosses the threshold during the turn.
	for _, s := range []string{"s1", "s2"} {
		appendTranscript(t, s, typedPrompt("p1"), assistantLine(67_000), assistantLine(150_000))
		runPrompt(t, cfg, promptInput(s, "p2", repo))
		appendTranscript(t, s, typedPrompt("p2"), assistantLine(296_000))
	}
	// The name in bold within an answer is not a section: the hook still blocks.
	if out := parseStop(t, runStop(t, cfg, stopInput("s2", "p2", repo, "Done: **Jalon** now counts the floor.", false))); out.Reason == "" {
		t.Errorf("stop = %+v, want a block", out)
	}
	// The reply already ends with a section the model gave of its own.
	if got := runStop(t, cfg, stopInput("s1", "p2", repo, "Done.\n\n> **Jalon** — Compact: keep the plan.", false)); got != "" {
		t.Errorf("stop output = %q, want nothing", got)
	}
	// The advice is recorded, so the next prompt does not give it again.
	if st, _ := advisor.Load(dir, "s1"); st.LastAdvised != 296_000 || st.AdvisedPrompt != "p2" {
		t.Errorf("state = %+v, want last advised 296000 at prompt p2", st)
	}
	appendTranscript(t, "s1", typedPrompt("p3"), assistantLine(301_000))
	if got := runPrompt(t, cfg, promptInput("s1", "p3", repo)); got != "" {
		t.Errorf("next prompt output = %q, want nothing", got)
	}
}

func TestStopHookFirstTurnCrossesTheThreshold(t *testing.T) {
	dir := useHome(t)
	cfg := configWith(t, thresholdsConfig)
	repo := gitRepo(t)
	// The session's first prompt: the transcript holds no size yet.
	if got := runPrompt(t, cfg, promptInput("s1", "p1", repo)); got != "" {
		t.Fatalf("prompt hook output = %q, want nothing", got)
	}
	appendTranscript(t, "s1", typedPrompt("p1"), assistantLine(25_000), assistantLine(210_000))
	out := parseStop(t, runStop(t, cfg, stopInput("s1", "p1", repo, "Done.", false)))
	if !strings.HasPrefix(out.Reason, "Jalon: context at 210K tokens.") {
		t.Errorf("reason = %q", out.Reason)
	}
	// The floor is read at Stop, from the turn's first request.
	if st, _ := advisor.Load(dir, "s1"); st.Floor != 25_000 || st.LastAdvised != 210_000 || st.AdvisedPrompt != "p1" {
		t.Errorf("state = %+v, want floor 25000, last advised 210000 at prompt p1", st)
	}
}

func TestStopHookBelowTheThresholdWritesOnlyTheState(t *testing.T) {
	dir, cfg := hookState(t, "s1", 100_000)
	repo := gitRepo(t)
	runPrompt(t, cfg, promptInput("s1", "p3", repo))
	appendTranscript(t, "s1", typedPrompt("p3"), assistantLine(120_000))
	home := os.Getenv("HOME")
	homeBefore, repoBefore := tree(t, home), tree(t, repo)
	if got := runStop(t, cfg, stopInput("s1", "p3", repo, "Done.", false)); got != "" {
		t.Errorf("output = %q, want nothing", got)
	}
	if st, _ := advisor.Load(dir, "s1"); st.Size != 120_000 || st.Prompt != "p3" {
		t.Errorf("state = %+v, want size 120000 recorded for p3", st)
	}
	expectFiles(t, "the stop hook in the home", created(t, home, homeBefore))
	expectFiles(t, "the stop hook in the project", created(t, repo, repoBefore))
}

func TestStopHookDoesNothing(t *testing.T) {
	off := "context:\n  enabled: false\n  advise_tokens: 200000\n  advise_step_tokens: 150000\n"
	tests := map[string]struct {
		cfg   string // "" for thresholdsConfig
		stdin func(repo string) string
	}{
		"already blocked":          {"", func(repo string) string { return stopInput("s1", "p1", repo, "no section", true) }},
		"turn not started by them": {"", func(repo string) string { return stopInput("s1", "p5", repo, "no section", false) }},
		"no prompt ID":             {"", func(repo string) string { return stopInput("s1", "", repo, "no section", false) }},
		"session never seen":       {"", func(repo string) string { return stopInput("s9", "p1", repo, "no section", false) }},
		"unsafe session":           {"", func(repo string) string { return stopInput("../s1", "p1", repo, "no section", false) }},
		"advisor disabled":         {off, func(repo string) string { return stopInput("s1", "p1", repo, "no section", false) }},
		"config does not parse":    {"listen: [\n", func(repo string) string { return stopInput("s1", "p1", repo, "no section", false) }},
		"input is not JSON":        {"", func(string) string { return "nope" }},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			// Advised at p1, the reply lacks the section, and the size has grown
			// past the step: anything but a stop for p1 would block.
			_, cfg := hookState(t, "s1", 210_000)
			repo := gitRepo(t)
			if runPrompt(t, cfg, promptInput("s1", "p1", repo)) == "" {
				t.Fatal("no advice")
			}
			appendTranscript(t, "s1", typedPrompt("p1"), assistantLine(400_000), assistantLine(9_000_000))
			if tt.cfg != "" {
				cfg = configWith(t, tt.cfg)
			}
			home := os.Getenv("HOME")
			before := snapshot(t, home)
			if got := runStop(t, cfg, tt.stdin(repo)); got != "" {
				t.Errorf("output = %q, want nothing", got)
			}
			if after := snapshot(t, home); after != before {
				t.Errorf("the stop hook wrote:\nbefore %s\nafter  %s", before, after)
			}
		})
	}
}

func TestStopHookUnknownClientIsSilentAndSaysWhy(t *testing.T) {
	_, cfg := hookState(t, "s1", 275_000)
	var errBuf bytes.Buffer
	old := stderr
	stderr = &errBuf
	defer func() { stderr = old }()
	var out bytes.Buffer
	args := []string{"-client", "nope", "-config", cfg}
	if err := runStopHook(context.Background(), args, strings.NewReader(stopInput("s1", "p1", t.TempDir(), "", false)), &out, hookNow); err != nil || out.Len() != 0 {
		t.Errorf("err=%v output=%q, want silence", err, out.String())
	}
	if !strings.Contains(errBuf.String(), `unknown client "nope"`) || !strings.Contains(errBuf.String(), "claude-code") {
		t.Errorf("stderr = %q", errBuf.String())
	}
	if err := runStopHook(context.Background(), []string{"-bogus"}, strings.NewReader(""), &out, hookNow); err == nil {
		t.Error("an invalid flag must be an error, for exit 1")
	}
}

// The hooks share bounded: work that outlasts the limit gives no output. The
// work blocks until released, so the test reads no clock.
func TestBoundedGivesUpAfterTheLimit(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	if got := bounded(context.Background(), time.Nanosecond, func() []byte {
		<-release
		return []byte("late")
	}); got != nil {
		t.Errorf("output = %q, want nothing at the limit", got)
	}
	if got := bounded(context.Background(), time.Hour, func() []byte { return []byte("on time") }); string(got) != "on time" {
		t.Errorf("output = %q, want the work's", got)
	}
}

// A program that runs claude -p reads the model's last message as its output:
// the hooks never advise a session no person typed in.
func TestProgramsAreNeverAdvised(t *testing.T) {
	t.Run("program resumes a session", func(t *testing.T) {
		dir := useHome(t)
		cfg := configWith(t, thresholdsConfig)
		repo := gitRepo(t)
		appendTranscript(t, "s1", programPrompt("p6"), assistantLine(startSize), programPrompt("p7"), assistantLine(300_000))
		if got := runPrompt(t, cfg, promptInput("s1", "p8", repo)); got != "" {
			t.Errorf("output = %q, want nothing", got)
		}
		if st, _ := advisor.Load(dir, "s1"); st.Size != 300_000 || st.Prompt != "p8" || st.LastAdvised != 0 || st.Typed {
			t.Errorf("state = %+v, want the size and the prompt ID recorded, no advice", st)
		}
		if _, err := os.Stat(filepath.Join(repo, ".jalon")); err == nil {
			t.Error("a handoff folder was created")
		}

		// A person then types in it: the prompt counts from the next one on.
		if got := runPrompt(t, cfg, promptInput("s1", "p9", repo)); got != "" {
			t.Errorf("output at the typed prompt = %q, want nothing: it is not in the transcript yet", got)
		}
		appendTranscript(t, "s1", typedPrompt("p9"), assistantLine(305_000))
		if got := runPrompt(t, cfg, promptInput("s1", "p10", repo)); !strings.Contains(got, "305K") {
			t.Errorf("output after the typed prompt = %q, want the advice", got)
		}
	})

	t.Run("recorded once", func(t *testing.T) {
		dir := useHome(t)
		cfg := configWith(t, thresholdsConfig)
		// The typed prompt is out of the part read, but the state recorded it.
		appendTranscript(t, "s1", assistantLine(startSize), assistantLine(300_000))
		if err := advisor.Record(dir, "s1", 100_000, hookNow, "p1", true, false); err != nil {
			t.Fatal(err)
		}
		if got := runPrompt(t, cfg, promptInput("s1", "p2", gitRepo(t))); !strings.Contains(got, "300K") {
			t.Errorf("output = %q, want the advice", got)
		}
	})

	t.Run("turn started by a program", func(t *testing.T) {
		_, cfg := hookState(t, "s1", 100_000)
		repo := gitRepo(t)
		runPrompt(t, cfg, promptInput("s1", "p6", repo))
		appendTranscript(t, "s1", programPrompt("p6"), assistantLine(400_000))
		if got := runStop(t, cfg, stopInput("s1", "p6", repo, "The task's output.", false)); got != "" {
			t.Errorf("output = %q, want nothing: the program's output is the last message", got)
		}
		assertNoAdvice(t, repo, "p6")
	})

	t.Run("prompt entry out of reach", func(t *testing.T) {
		_, cfg := hookState(t, "s1", 100_000)
		repo := gitRepo(t)
		runPrompt(t, cfg, promptInput("s1", "p1", repo))
		// The transcript holds no entry for p1, only the earlier typed p0.
		appendTranscript(t, "s1", assistantLine(400_000))
		if got := runStop(t, cfg, stopInput("s1", "p1", repo, "Done.", false)); got != "" {
			t.Errorf("output = %q, want nothing", got)
		}
		assertNoAdvice(t, repo, "p1")
	})

	// The reminder path: a program resumes a session a person typed in, the
	// prompt hook advises, and the program's turn must still end on its own
	// last message.
	t.Run("reminder, turn started by a program", func(t *testing.T) {
		_, cfg := hookState(t, "s1", 210_000)
		repo := gitRepo(t)
		if runPrompt(t, cfg, promptInput("s1", "p6", repo)) == "" {
			t.Fatal("no advice")
		}
		appendTranscript(t, "s1", programPrompt("p6"), assistantLine(212_000))
		if got := runStop(t, cfg, stopInput("s1", "p6", repo, "The task's output.", false)); got != "" {
			t.Errorf("output = %q, want nothing: the program's output is the last message", got)
		}
	})

	t.Run("reminder, prompt entry out of reach", func(t *testing.T) {
		_, cfg := hookState(t, "s1", 210_000)
		repo := gitRepo(t)
		if runPrompt(t, cfg, promptInput("s1", "p1", repo)) == "" {
			t.Fatal("no advice")
		}
		// The transcript holds no entry for p1, only the earlier typed p0.
		appendTranscript(t, "s1", assistantLine(212_000))
		if got := runStop(t, cfg, stopInput("s1", "p1", repo, "Done.", false)); got != "" {
			t.Errorf("output = %q, want nothing", got)
		}
	})
}

// assertNoAdvice fails when session s1's state records an advice, or when the
// handoff folder was created in repo. The stop hook may record the size: it
// looks for the typed prompt only once a reset is due.
func assertNoAdvice(t *testing.T, repo, prompt string) {
	t.Helper()
	st, _ := advisor.Load(filepath.Join(os.Getenv("HOME"), ".jalon", "sessions"), "s1")
	if st.LastAdvised != 0 || st.AdvisedPrompt == prompt || st.Proposed != "" {
		t.Errorf("state = %+v, want no advice", st)
	}
	if _, err := os.Stat(filepath.Join(repo, ".jalon")); err == nil {
		t.Error("the handoff folder was created")
	}
}

// writeJalonSkills writes Jalon's skills in the test's home, as jalon init does.
func writeJalonSkills(t *testing.T) {
	t.Helper()
	skills, err := claudecode.Adapter{}.Skills("/opt/homebrew/bin/jalon")
	if err != nil {
		t.Fatal(err)
	}
	for _, sk := range skills {
		if err := os.MkdirAll(filepath.Dir(sk.Path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(sk.Path, sk.Content, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestAdviseAsked covers the guard that tells the advise command from a prompt
// that merely mentions it.
func TestAdviseAsked(t *testing.T) {
	useHome(t)
	writeJalonSkills(t)
	for _, tt := range []struct {
		text, words string
		asked       bool
	}{
		{"/jalon-advise", "", true},
		{"/jalon-advise some words", "some words", true},
		{"/jalon-advised", "", false},
		{"please run /jalon-advise", "", false},
	} {
		words, asked := adviseAsked(tt.text, claudecode.Adapter{})
		if asked != tt.asked || words != tt.words {
			t.Errorf("adviseAsked(%q) = %q, %v; want %q, %v", tt.text, words, asked, tt.words, tt.asked)
		}
	}
}

func TestPromptHookAnswersTheAdviseCommand(t *testing.T) {
	adviseInput := func(session, promptID, cwd, text string) string {
		b, _ := json.Marshal(map[string]string{"session_id": session, "prompt_id": promptID, "cwd": cwd, "transcript_path": transcriptFile(session), "hook_event_name": "UserPromptSubmit", "prompt": text})
		return string(b)
	}
	t.Run("skill not installed", func(t *testing.T) {
		_, cfg := hookState(t, "s1", 120_000)
		if got := runPrompt(t, cfg, adviseInput("s1", "p1", gitRepo(t), "/jalon-advise")); got != "" {
			t.Errorf("output = %q, want nothing", got)
		}
	})
	t.Run("size not known yet", func(t *testing.T) {
		dir := useHome(t)
		writeJalonSkills(t)
		var out hookOutput
		raw := runPrompt(t, configWith(t, thresholdsConfig), adviseInput("s1", "p1", gitRepo(t), "/jalon-advise"))
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatalf("output %q: %v", raw, err)
		}
		if out.SystemMessage != "Jalon: advice asked." || !strings.HasPrefix(out.HookSpecificOutput.AdditionalContext, "Jalon: the user typed /jalon-advise ") {
			t.Errorf("output = %+v", out)
		}
		if st, _ := advisor.Load(dir, "s1"); st.LastAdvised != 0 || st.AdvisedPrompt != "" || st.Proposed == "" {
			t.Errorf("state = %+v, want a proposed handoff and no advised size", st)
		}
	})
	if strings.HasPrefix(adviseAskedPrefix, advisor.MessagePrefix) {
		t.Error("the advice asked message starts like an advice: the report would count it")
	}
}

// TestAskedAdviceSendsTheThresholdBody fails when the advice the user asks for
// and the one a threshold gives do not send the same instruction body: the
// wording has one source, instructionBody, and only the openings differ. Both
// are read from the hook's output, so no copy of the wording is written here.
func TestAskedAdviceSendsTheThresholdBody(t *testing.T) {
	repo := gitRepo(t)
	body := func(t *testing.T, size int, text string) string {
		t.Helper()
		_, cfg := hookState(t, "s1", size)
		// With a tool result in reach both bodies carry the list, so a list
		// wired into one path and not the other shows up here.
		appendTranscript(t, "s1", toolUseLine("t1", "Read", "file_path", "/src/parser.go"), toolResultLine("t1", 12_000))
		writeJalonSkills(t)
		raw := runPrompt(t, cfg, hookInputText("s1", repo, text))
		var out hookOutput
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatalf("output %q: %v", raw, err)
		}
		_, after, ok := strings.Cut(out.HookSpecificOutput.AdditionalContext, "before any file you write, ")
		if !ok {
			t.Fatalf("no opening in %q", out.HookSpecificOutput.AdditionalContext)
		}
		return after
	}
	var asked, crossed string
	t.Run("asked below the threshold", func(t *testing.T) { asked = body(t, 120_000, "/jalon-advise") })
	t.Run("threshold crossed", func(t *testing.T) { crossed = body(t, 212_000, "hi") })
	if asked != crossed {
		t.Errorf("the asked advice's body differs from the threshold advice's\n got: %q\nwant: %q", asked, crossed)
	}
	// The fixture must keep carrying the list, or the comparison proves nothing.
	if !strings.Contains(crossed, "- Read /src/parser.go, about ") {
		t.Errorf("the threshold advice names no tool result: %q", crossed)
	}
}

func TestPromptHookAnswersTheHandoffCommand(t *testing.T) {
	handoffInput := func(session, promptID, cwd, text string) string {
		b, _ := json.Marshal(map[string]string{"session_id": session, "prompt_id": promptID, "cwd": cwd, "transcript_path": transcriptFile(session), "hook_event_name": "UserPromptSubmit", "prompt": text})
		return string(b)
	}
	parse := func(t *testing.T, raw string) hookOutput {
		t.Helper()
		var out hookOutput
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatalf("output %q: %v", raw, err)
		}
		return out
	}
	t.Run("not the command", func(t *testing.T) {
		for _, text := range []string{"/jalon-handoffs", "please run /jalon-handoff", "/jalon-handoff-x now"} {
			_, cfg := hookState(t, "s1", 120_000)
			writeJalonSkills(t)
			if got := runPrompt(t, cfg, handoffInput("s1", "p1", gitRepo(t), text)); got != "" {
				t.Errorf("%q: output = %q, want nothing", text, got)
			}
		}
	})
	t.Run("skill not installed", func(t *testing.T) {
		_, cfg := hookState(t, "s1", 120_000)
		if got := runPrompt(t, cfg, handoffInput("s1", "p1", gitRepo(t), "/jalon-handoff")); got != "" {
			t.Errorf("output = %q, want nothing", got)
		}
	})
	t.Run("thread continued", func(t *testing.T) {
		dir, cfg := hookState(t, "s1", 120_000)
		writeJalonSkills(t)
		repo := gitRepo(t)
		parent := "2026-10-11/0904-a1b2c3d4-x.md"
		path := writeHandoff(t, repo, parent)
		// The session's first prompt resumes from the handoff.
		runPrompt(t, cfg, handoffInput("s1", "p0", repo, "/jalon-resume "+path))
		ctxt := parse(t, runPrompt(t, cfg, handoffInput("s1", "p1", repo, "/jalon-handoff"))).HookSpecificOutput.AdditionalContext
		if !strings.Contains(ctxt, `Its first lines are "Follows: `+parent+`" and "Session: s1".`) ||
			!strings.Contains(ctxt, "/2026-10-12/0900-a1b2c3d4-<short-slug>.md") || strings.Contains(ctxt, "say what to stress") {
			t.Errorf("additionalContext = %q", ctxt)
		}
		if st, _ := advisor.Load(dir, "s1"); st.Thread != "a1b2c3d4" || st.Parent != parent || st.AdvisedPrompt != "p1" {
			t.Errorf("state = %+v", st)
		}
	})
	t.Run("size not known yet", func(t *testing.T) {
		dir := useHome(t)
		writeJalonSkills(t)
		out := parse(t, runPrompt(t, configWith(t, thresholdsConfig), handoffInput("s1", "p1", gitRepo(t), "/jalon-handoff")))
		if out.SystemMessage != "Jalon: handoff asked." || !strings.HasPrefix(out.HookSpecificOutput.AdditionalContext, "Jalon: the user typed /jalon-handoff ") {
			t.Errorf("output = %+v", out)
		}
		if st, _ := advisor.Load(dir, "s1"); st.LastAdvised != 0 || st.AdvisedPrompt != "" || st.Proposed == "" {
			t.Errorf("state = %+v, want a proposed handoff and no advised size", st)
		}
	})
	t.Run("stop hook reminder and write-back", func(t *testing.T) {
		_, cfg := hookState(t, "s1", 120_000)
		writeJalonSkills(t)
		repo := gitRepo(t)
		if runPrompt(t, cfg, handoffInput("s1", "p1", repo, "/jalon-handoff")) == "" {
			t.Fatal("no instruction")
		}
		appendTranscript(t, "s1", typedPrompt("p1"), assistantLine(121_000))
		if out := parseStop(t, runStop(t, cfg, stopInput("s1", "p1", repo, "Done.", false))); !strings.HasPrefix(out.Reason, "Jalon: reminder, context at 120K tokens: ") {
			t.Errorf("reason = %q", out.Reason)
		}
		st, _ := advisor.Load(filepath.Join(os.Getenv("HOME"), ".jalon", "sessions"), "s1")
		written := writeHandoff(t, repo, st.Proposed+"-parser.md")
		if ctxt := parse(t, runPrompt(t, cfg, handoffInput("s1", "p2", repo, "hi"))).HookSpecificOutput.AdditionalContext; !strings.HasPrefix(ctxt, "Jalon: the handoff "+written+" was written") {
			t.Errorf("write-back = %q", ctxt)
		}
	})
	t.Run("written then compacted", func(t *testing.T) {
		dir, cfg := hookState(t, "s1", 120_000)
		writeJalonSkills(t)
		repo := gitRepo(t)
		runPrompt(t, cfg, handoffInput("s1", "p1", repo, "/jalon-handoff"))
		before, _ := advisor.Load(dir, "s1")
		written := writeHandoff(t, repo, before.Proposed+"-alpha.md")
		appendTranscript(t, "s1", `{"type":"system","subtype":"compact_boundary","compactMetadata":{"trigger":"manual","postTokens":22000}}`+"\n", assistantLine(30_000))
		ctxt := parse(t, runPrompt(t, cfg, handoffInput("s1", "p2", repo, "/jalon-handoff"))).HookSpecificOutput.AdditionalContext
		if !strings.Contains(ctxt, "The handoff "+written+" is already written in this session: update it in place") ||
			!strings.Contains(ctxt, "/"+before.Proposed+"-<short-slug>.md") {
			t.Errorf("additionalContext = %q", ctxt)
		}
		if st, _ := advisor.Load(dir, "s1"); st.Proposed != before.Proposed || st.Parent != before.Parent || st.Thread != before.Thread || st.AdvisedPrompt != "p2" {
			t.Errorf("state = %+v, want the name, parent and thread of %+v", st, before)
		}
	})
	t.Run("proposed but not written", func(t *testing.T) {
		dir, cfg := hookState(t, "s1", 120_000)
		writeJalonSkills(t)
		repo := gitRepo(t)
		runPrompt(t, cfg, handoffInput("s1", "p1", repo, "/jalon-handoff"))
		before, _ := advisor.Load(dir, "s1")
		// A later minute names a new handoff, so a kept name would show.
		ctxt := parse(t, runPromptAt(t, cfg, handoffInput("s1", "p2", repo, "/jalon-handoff"), hookNow.Add(time.Minute))).HookSpecificOutput.AdditionalContext
		if strings.Contains(ctxt, "already written") {
			t.Errorf("additionalContext = %q", ctxt)
		}
		if st, _ := advisor.Load(dir, "s1"); st.Proposed == before.Proposed {
			t.Errorf("proposed = %q, want a new name", st.Proposed)
		}
	})
	t.Run("line to copy after background work", func(t *testing.T) {
		_, cfg := hookState(t, "s1", 120_000)
		writeJalonSkills(t)
		ctxt := parse(t, runPrompt(t, cfg, handoffInput("s1", "p1", gitRepo(t), "/jalon-handoff"))).HookSpecificOutput.AdditionalContext
		if !strings.Contains(ctxt, "copies once the work has reported: /jalon-handoff, alone.") {
			t.Errorf("additionalContext = %q", ctxt)
		}
		// The section comes before the handoff here too: a model that wrote the
		// file first gave the compact line without the section.
		section, file := strings.Index(ctxt, "The section then recommends a compact"), strings.Index(ctxt, "After the section, write that handoff now")
		if section < 0 || file < section {
			t.Errorf("additionalContext = %q, want the section before the handoff", ctxt)
		}
	})
	if strings.HasPrefix(handoffAskedPrefix, advisor.MessagePrefix) {
		t.Error("the handoff message starts like an advice: the report would count it")
	}
}

// bodyOfGolden is the instruction body a recorded hook output holds.
func bodyOfGolden(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(goldenDir, name))
	if err != nil {
		t.Fatal(err)
	}
	var out hookOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	_, body, ok := strings.Cut(out.HookSpecificOutput.AdditionalContext, "before any file you write, ")
	if !ok {
		t.Fatalf("no opening in %s", name)
	}
	return body
}

// TestOutputsListFitsTheInstruction measures what the list adds to the advice,
// against the same advice given with no tool result in reach: one sentence and
// one line per result, before the ten-line limit the section is held to.
func TestOutputsListFitsTheInstruction(t *testing.T) {
	with := strings.Split(bodyOfGolden(t, "hook-crossing-outputs.golden"), "\n")
	without := strings.Split(bodyOfGolden(t, "hook-crossing.golden"), "\n")
	if n := len(with) - len(without); n != 5 {
		t.Fatalf("the list adds %d lines, want 5: one sentence over two, and three results", n)
	}
	// The added lines sit where the bodies first differ.
	i := 0
	for i < len(without) && with[i] == without[i] {
		i++
	}
	added := with[i : i+5]
	if !strings.HasPrefix(added[0], "These are the largest tool results") || !strings.HasSuffix(added[1], "drops:") {
		t.Errorf("the sentence is %q / %q", added[0], added[1])
	}
	for _, line := range added[2:] {
		if !strings.HasPrefix(line, "- ") {
			t.Errorf("result line = %q", line)
		}
	}
	// What follows is the limit the section is held to, unmoved.
	if rest := strings.Join(with[i+5:], "\n"); rest != strings.Join(without[i:], "\n") ||
		!strings.HasPrefix(rest, "Keep the section under 10 lines") {
		t.Errorf("the body after the list is %q", rest)
	}
}

// A result the collection kept without reaching the call it answers is named
// as such: the call may be outside what was read, past a compaction, or beyond
// the deadline the collection stopped at, and saying Jalon did not read it
// would be false in the last two cases.
func TestOutputsListNamesAResultItCouldNotName(t *testing.T) {
	got := outputsList([]transcript.Output{{Tool: "Read", Target: "/src/parser.go", Bytes: 49_152}, {Bytes: 49_152, ID: "t1"}})
	if !strings.Contains(got, "- Read /src/parser.go, about 48 KB\n") ||
		!strings.Contains(got, "- a result Jalon could not name, about 48 KB\n") ||
		strings.Contains(got, "did not read") {
		t.Errorf("list = %q", got)
	}
}

// subagentConfig is thresholdsConfig with the advice inside subagents on.
const subagentConfig = thresholdsConfig + "  subagent_advice: true\n"

// subagentFile is where Claude Code keeps the transcript of a subagent of a
// session whose transcript is transcriptFile(session).
func subagentFile(session, agent string) string {
	return filepath.Join(os.Getenv("HOME"), "transcripts", session, "subagents", "agent-"+agent+".jsonl")
}

// sidechainLine is a subagent's request of the given prompt size: every entry
// of a subagent's file is a sidechain one.
func sidechainLine(size int) string {
	return strings.Replace(assistantLine(size), `"isSidechain":false`, `"isSidechain":true`, 1)
}

func appendSubagent(t *testing.T, session, agent string, lines ...string) {
	t.Helper()
	path := subagentFile(session, agent)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, l := range lines {
		if _, err := f.WriteString(l); err != nil {
			t.Fatal(err)
		}
	}
}

// subagentInput is the PostToolUse input of a tool call inside subagent agent;
// "" for agent is a tool call of the main conversation, which has no agent_id.
func subagentInput(session, agent string) string {
	in := map[string]string{"session_id": session, "transcript_path": transcriptFile(session), "hook_event_name": "PostToolUse", "tool_name": "Bash"}
	if agent != "" {
		in["agent_id"], in["agent_type"] = agent, "general-purpose"
	}
	b, _ := json.Marshal(in)
	return string(b)
}

func runSubagent(t *testing.T, configPath, stdin string) string {
	t.Helper()
	var out bytes.Buffer
	if err := runSubagentHook(context.Background(), []string{"-config", configPath}, strings.NewReader(stdin), &out, hookNow); err != nil {
		t.Fatalf("hook subagent: %v", err)
	}
	return out.String()
}

func TestSubagentHookAdvisesOnceAtTheCrossing(t *testing.T) {
	dir := useHome(t)
	cfg := configWith(t, subagentConfig)
	in := subagentInput("s1", "a1")

	// The subagent starts at 30K: 150K above it is the threshold.
	appendSubagent(t, "s1", "a1", sidechainLine(30_000), sidechainLine(170_000))
	if out := runSubagent(t, cfg, in); out != "" {
		t.Errorf("below the threshold: %q", out)
	}
	appendSubagent(t, "s1", "a1", sidechainLine(185_000))
	out := runSubagent(t, cfg, in)
	if !strings.Contains(out, `"hookEventName":"PostToolUse"`) || !strings.Contains(out, "185K tokens, 155K above its first request") {
		t.Errorf("at the crossing: %q", out)
	}
	for _, not := range []string{"push", "merge", "systemMessage"} {
		if strings.Contains(out, not) {
			t.Errorf("the advice says %q: %s", not, out)
		}
	}
	// Later tool calls, below the next step: silent.
	appendSubagent(t, "s1", "a1", sidechainLine(200_000))
	if out := runSubagent(t, cfg, in); out != "" {
		t.Errorf("after the advice: %q", out)
	}
	// advise_step_tokens above the advice: given again.
	appendSubagent(t, "s1", "a1", sidechainLine(335_000))
	if out := runSubagent(t, cfg, in); !strings.Contains(out, "335K tokens") {
		t.Errorf("a step later: %q", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "s1.json")); err == nil {
		t.Error("the subagent hook wrote the session's own state")
	}
}

func TestSubagentHookAfterACompactionInTheSubagent(t *testing.T) {
	useHome(t)
	cfg := configWith(t, subagentConfig)
	in := subagentInput("s1", "a1")
	appendSubagent(t, "s1", "a1", sidechainLine(30_000), sidechainLine(190_000))
	if out := runSubagent(t, cfg, in); out == "" {
		t.Fatal("no advice at the crossing")
	}
	appendSubagent(t, "s1", "a1", `{"type":"system","subtype":"compact_boundary","isSidechain":true,"compactMetadata":{"postTokens":20000}}`+"\n")
	if out := runSubagent(t, cfg, in); out != "" {
		t.Errorf("right after the compaction: %q", out)
	}
	// Regrown past the threshold above its first request, less than a step above
	// the last advice: the compaction reset it, so it is given again.
	appendSubagent(t, "s1", "a1", sidechainLine(185_000))
	if out := runSubagent(t, cfg, in); !strings.Contains(out, "185K tokens") {
		t.Errorf("regrown after the compaction: %q", out)
	}
}

func TestSubagentHookIsSilentOutsideASubagent(t *testing.T) {
	tests := map[string]struct{ cfg, stdin string }{
		"main conversation": {subagentConfig, subagentInput("s1", "")},
		"feature off":       {thresholdsConfig, subagentInput("s1", "a1")},
		"context off":       {"context:\n  enabled: false\n  subagent_advice: true\n", subagentInput("s1", "a1")},
		"no subagent file":  {subagentConfig, subagentInput("s1", "a2")},
		"unsafe agent id":   {subagentConfig, strings.Replace(subagentInput("s1", "a1"), `"a1"`, `"../a1"`, 1)},
		"unsafe session":    {subagentConfig, strings.Replace(subagentInput("s1", "a1"), `"session_id":"s1"`, `"session_id":"../s1"`, 1)},
		"malformed":         {subagentConfig, `{"agent_id":`},
		"empty":             {subagentConfig, ``},
		"not a transcript":  {subagentConfig, `{"session_id":"s1","agent_id":"a1","transcript_path":"/"}`},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			dir := useHome(t)
			// Past the threshold in the main conversation and in subagent a1.
			appendTranscript(t, "s1", typedPrompt("p0"), assistantLine(startSize), assistantLine(300_000))
			appendSubagent(t, "s1", "a1", sidechainLine(30_000), sidechainLine(300_000))
			if out := runSubagent(t, configWith(t, tt.cfg), tt.stdin); out != "" {
				t.Errorf("output = %q, want none", out)
			}
			if entries, _ := os.ReadDir(dir); len(entries) != 0 {
				t.Errorf("state written: %v", entries)
			}
		})
	}
}
