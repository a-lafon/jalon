package transcript

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The fixtures in testdata are excerpts of real transcripts with every string
// replaced by x's (at most 600 of them) except the structural fields.
// session.jsonl holds one user turn, a compaction, and a second user turn.
// resumed.jsonl repeats the compaction entry, as a resumed session file does.

func readFixture(t *testing.T, r *Reader, name string) Conversation {
	t.Helper()
	c, err := r.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestReadSessionFixture(t *testing.T) {
	r := NewReader()
	c := readFixture(t, r, "session.jsonl")

	want := Coverage{Files: 1, Read: 140, Interpreted: 54, Ignored: 86, Skipped: 0, Compactions: 1}
	if r.Coverage != want {
		t.Errorf("coverage = %+v, want %+v", r.Coverage, want)
	}
	if len(c.Turns) != 2 {
		t.Fatalf("turns = %+v, want 2", c.Turns)
	}
	// Two prompts have origin kind human, one has kind peer: only people count.
	if c.Human != 2 {
		t.Errorf("human prompts = %d, want 2", c.Human)
	}
	if p := c.Turns[0].Prompt; p != "xxxxxxxxxxxx" {
		t.Errorf("prompt = %q, want the typed text", p)
	}
	if c.Turns[0].Request != 0 || c.Turns[1].Request != 5 {
		t.Errorf("first request of the turns = %d, %d, want 0 and 5", c.Turns[0].Request, c.Turns[1].Request)
	}
	// A prompt is sized by the first request that answered it.
	if c.Turns[0].PromptTokens != 275841 || c.Turns[1].PromptTokens != 75417 {
		t.Errorf("prompt tokens = %d, %d", c.Turns[0].PromptTokens, c.Turns[1].PromptTokens)
	}
	if got := len(c.Requests); got != 12 {
		t.Errorf("requests = %d, want 12 (one per distinct message id)", got)
	}
	for _, req := range c.Requests {
		if req.PromptTokens == 0 || req.Turn < 0 || req.Turn > 1 {
			t.Fatalf("bad request %+v", req)
		}
	}

	if len(c.Compactions) != 1 {
		t.Fatalf("compactions = %+v", c.Compactions)
	}
	comp := c.Compactions[0]
	if comp.Trigger != "manual" || comp.PreTokens != 283512 {
		t.Errorf("compaction = %+v", comp)
	}
	if comp.AfterTurns != 1 || comp.AfterRequests != 5 {
		t.Errorf("compaction position = %d turns, %d requests, want 1 and 5", comp.AfterTurns, comp.AfterRequests)
	}
	if comp.Time.UTC() != time.Date(2026, 10, 6, 8, 5, 41, 268e6, time.UTC) {
		t.Errorf("compaction time = %v", comp.Time)
	}

	var results, resultBytes int
	for _, b := range c.Blocks {
		if b.ToolResult {
			results++
			resultBytes += b.Bytes
		}
		if b.Bytes <= 0 {
			t.Errorf("block without size: %+v", b)
		}
	}
	if results != 14 || resultBytes == 0 {
		t.Errorf("tool results = %d (%d bytes), want 14", results, resultBytes)
	}
}

func TestCompactionRepeatedAcrossFilesCountsOnce(t *testing.T) {
	r := NewReader()
	first := readFixture(t, r, "session.jsonl")
	second := readFixture(t, r, "resumed.jsonl")
	third := readFixture(t, r, "resumed.jsonl")

	if len(first.Compactions) != 1 || len(second.Compactions) != 0 || len(third.Compactions) != 0 {
		t.Errorf("compactions per file = %d, %d, %d, want 1, 0, 0", len(first.Compactions), len(second.Compactions), len(third.Compactions))
	}
	if r.Coverage.Compactions != 1 || r.Coverage.Files != 3 {
		t.Errorf("coverage = %+v", r.Coverage)
	}
}

func TestCompactionRepeatedInOneFile(t *testing.T) {
	boundary := `{"type":"system","subtype":"compact_boundary","uuid":"u1","timestamp":"2026-10-06T08:00:00Z","compactMetadata":{"trigger":"auto","preTokens":900}}`
	c, err := NewReader().Read("mem", strings.NewReader(boundary+"\n"+boundary+"\n"))
	if err != nil || len(c.Compactions) != 1 || c.Compactions[0].Trigger != "auto" || c.Compactions[0].PreTokens != 900 {
		t.Errorf("compactions = %+v, err %v", c.Compactions, err)
	}
}

func TestUnknownEntriesAreSkippedAndCounted(t *testing.T) {
	lines := []string{
		`{"type":"hologram","uuid":"a","timestamp":"2026-10-06T08:00:00Z"}`, // unknown type
		`not json at all`, // not JSON
		`{"uuid":"b"}`,    // no type
		`{"type":"user","timestamp":"2026-10-06T08:00:01Z","message":{"content":42}}`,                  // content of an unknown shape
		`{"type":"user","timestamp":"yesterday","message":{"content":"hi"}}`,                           // bad timestamp
		`{"type":"system","subtype":"compact_boundary","uuid":"c","timestamp":"2026-10-06T08:00:02Z"}`, // boundary without metadata
		``,
		`{"type":"attachment","uuid":"d"}`,       // known and unused
		`{"type":"api-request-blob","uuid":"e"}`, // a copy of a request, known and unused
		userText("2026-10-06T08:00:03Z", "hello"), // still read after all of that
		assistant("2026-10-06T08:00:04Z", "m1", 10, 20, 30, 100),
	}
	r := NewReader()
	c, err := r.Read("mem", strings.NewReader(strings.Join(lines, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	want := Coverage{Files: 1, Read: 10, Interpreted: 2, Ignored: 2, Skipped: 6}
	if r.Coverage != want {
		t.Errorf("coverage = %+v, want %+v", r.Coverage, want)
	}
	if len(c.Turns) != 1 || c.Turns[0].PromptTokens != 60 {
		t.Errorf("turns = %+v, want one of 60 prompt tokens", c.Turns)
	}
	if got := r.Coverage.SkippedShare(); got != 0.6 {
		t.Errorf("skipped share = %v", got)
	}
}

func TestTurnsToolResultsAndSidechains(t *testing.T) {
	lines := []string{
		userText("2026-10-06T08:00:00Z", "first"),
		assistant("2026-10-06T08:00:01Z", "m1", 1, 1000, 0, 5),
		assistant("2026-10-06T08:00:01Z", "m1", 1, 1000, 0, 5), // another block of the same request
		toolResult("2026-10-06T08:00:02Z", 300),
		assistant("2026-10-06T08:00:03Z", "m2", 1, 1500, 0, 5),
		userText("2026-10-06T08:00:04Z", "never answered"),
		sidechain(userText("2026-10-06T08:00:05Z", "subagent prompt")),
		sidechain(assistant("2026-10-06T08:00:05Z", "s1", 1, 90000, 0, 5)),
		userText("2026-10-06T08:00:06Z", "second"),
		assistant("2026-10-06T08:00:07Z", "m3", 1, 1600, 400, 5),
		`{"type":"user","isMeta":true,"timestamp":"2026-10-06T08:00:08Z","message":{"content":"meta"}}`,
		`{"type":"assistant","timestamp":"2026-10-06T08:00:09Z","message":{"id":"syn","content":[{"type":"text","text":"x"}],"usage":{"input_tokens":0}}}`,
	}
	r := NewReader()
	c, err := r.Read("mem", strings.NewReader(strings.Join(lines, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Turns) != 2 || c.Turns[0].PromptTokens != 1001 || c.Turns[1].PromptTokens != 2001 {
		t.Fatalf("turns = %+v", c.Turns)
	}
	if len(c.Requests) != 3 || c.Requests[1].Turn != 0 || c.Requests[2].Turn != 1 {
		t.Errorf("requests = %+v", c.Requests)
	}
	var turnOfResult = -1
	for _, b := range c.Blocks {
		if b.ToolResult {
			turnOfResult = b.Turn
			if b.Bytes < 300 {
				t.Errorf("tool result of %d bytes, want at least its 300 bytes of content", b.Bytes)
			}
		}
	}
	if turnOfResult != 0 {
		t.Errorf("tool result belongs to turn %d, want 0", turnOfResult)
	}
	// The unanswered prompt is not a turn, but its bytes are part of the context.
	if c.Turns[1].Block != 6 {
		t.Errorf("second turn block = %d, want 6", c.Turns[1].Block)
	}
	if r.Coverage.Ignored != 2 || r.Coverage.Skipped != 0 {
		t.Errorf("coverage = %+v, want the two sidechain entries ignored", r.Coverage)
	}
}

func TestReadDirFiltersByModTimeAndSortsOldestFirst(t *testing.T) {
	dir := t.TempDir()
	write := func(project, name string, age time.Duration) {
		t.Helper()
		p := filepath.Join(dir, project)
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
		f := filepath.Join(p, name)
		if err := os.WriteFile(f, []byte(userText("2026-10-06T08:00:00Z", "x")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		mod := time.Now().Add(-age)
		if err := os.Chtimes(f, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	write("p1", "new.jsonl", time.Hour)
	write("p2", "old.jsonl", 72*time.Hour)
	write("p1", "ignored.txt", time.Hour)
	if err := os.MkdirAll(filepath.Join(dir, "p1", "nested"), 0o700); err != nil {
		t.Fatal(err)
	}

	r := NewReader()
	convs, err := r.ReadDir(dir, time.Now().Add(-24*time.Hour))
	if err != nil || len(convs) != 1 || filepath.Base(convs[0].File) != "new.jsonl" {
		t.Fatalf("recent = %+v, err %v", convs, err)
	}
	if convs[0].Project != filepath.Join(dir, "p1") {
		t.Errorf("project = %q, want the folder of the file", convs[0].Project)
	}
	convs, err = NewReader().ReadDir(dir, time.Time{})
	if err != nil || len(convs) != 2 || filepath.Base(convs[0].File) != "old.jsonl" {
		t.Fatalf("all = %+v, err %v", convs, err)
	}

	// One project's folder holds the session files directly.
	convs, err = NewReader().ReadDir(filepath.Join(dir, "p1"), time.Time{})
	if err != nil || len(convs) != 1 || filepath.Base(convs[0].File) != "new.jsonl" || convs[0].Project != filepath.Join(dir, "p1") {
		t.Fatalf("one project = %+v, err %v", convs, err)
	}
}

func TestCwdIsTheFirstOneRecorded(t *testing.T) {
	withCwd := func(line, cwd string) string {
		return strings.Replace(line, `{"type"`, fmt.Sprintf(`{"cwd":%q,"type"`, cwd), 1)
	}
	for name, tc := range map[string]struct {
		lines []string
		want  string
	}{
		"first entry with one": {[]string{
			`{"type":"queue-operation","timestamp":"2026-10-06T07:59:00Z"}`,
			withCwd(userText("2026-10-06T08:00:00Z", "x"), "/work/app"),
			withCwd(assistant("2026-10-06T08:00:01Z", "m1", 1, 100, 0, 5), "/work/app/sub"),
		}, "/work/app"},
		"none": {[]string{
			userText("2026-10-06T08:00:00Z", "x"),
			assistant("2026-10-06T08:00:01Z", "m1", 1, 100, 0, 5),
		}, ""},
	} {
		c, err := NewReader().Read("/p/s1.jsonl", strings.NewReader(strings.Join(tc.lines, "\n")))
		if err != nil || c.Cwd != tc.want || c.Project != "/p" {
			t.Errorf("%s: cwd %q, project %q, err %v, want cwd %q in /p", name, c.Cwd, c.Project, err, tc.want)
		}
	}
}

func TestReadDirSkipsAFileDeletedAfterTheListing(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "p"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"gone.jsonl", "kept.jsonl"} {
		if err := os.WriteFile(filepath.Join(dir, "p", name), []byte(userText("2026-10-06T08:00:00Z", "x")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	defer func(orig func(string) (*os.File, error)) { openFile = orig }(openFile)
	openFile = func(path string) (*os.File, error) {
		if filepath.Base(path) == "gone.jsonl" {
			os.Remove(path) // deleted between the listing and the open
		}
		return os.Open(path)
	}
	convs, err := NewReader().ReadDir(dir, time.Time{})
	if err != nil || len(convs) != 1 || filepath.Base(convs[0].File) != "kept.jsonl" {
		t.Fatalf("convs = %+v, err %v, want kept.jsonl only", convs, err)
	}
}

func TestReadDirReadsTheSubagentsOfASession(t *testing.T) {
	dir := t.TempDir()
	subs := filepath.Join(dir, "p", "s1", "subagents")
	if err := os.MkdirAll(subs, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(path string, lines ...string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(dir, "p", "s1.jsonl"), userText("2026-10-06T08:00:00Z", "x"), assistant("2026-10-06T08:00:01Z", "m1", 1, 100, 0, 5))
	write(filepath.Join(subs, "agent-a.jsonl"),
		sidechain(userText("2026-10-06T08:01:00Z", "task")),
		sidechain(assistant("2026-10-06T08:01:01Z", "a1", 2, 10_000, 5_000, 5)),
		sidechain(assistant("2026-10-06T08:01:01Z", "a1", 2, 10_000, 5_000, 5)), // a second content block
		sidechain(assistant("2026-10-06T08:01:02Z", "a2", 2, 15_000, 3_000, 5)),
		`{"type":"hologram"}`,
	)
	write(filepath.Join(subs, "agent-a.meta.json"), `{"agentType":"general-purpose","description":"not kept"}`)
	write(filepath.Join(subs, "agent-b.jsonl"), sidechain(assistant("2026-10-06T08:02:00Z", "b1", 1, 0, 9_000, 5)))

	r := NewReader()
	convs, err := r.ReadDir(dir, time.Time{})
	if err != nil || len(convs) != 1 {
		t.Fatalf("convs = %+v, err %v", convs, err)
	}
	got := convs[0].Subagents
	if len(got) != 2 || got[0].Type != "general-purpose" || got[1].Type != "" {
		t.Fatalf("subagents = %+v, want general-purpose then one with no type", got)
	}
	if rs := got[0].Requests; len(rs) != 2 || rs[0].PromptTokens != 15_002 || rs[1].PromptTokens != 18_002 || rs[1].CacheRead != 15_000 {
		t.Errorf("agent-a requests = %+v, want 15,002 then 18,002", rs)
	}
	if rs := got[1].Requests; len(rs) != 1 || rs[0].PromptTokens != 9_001 {
		t.Errorf("agent-b requests = %+v, want 9,001", rs)
	}
	if len(convs[0].Requests) != 1 {
		t.Errorf("main requests = %+v, want the session's own only", convs[0].Requests)
	}
	// 2 session lines, 6 subagent lines: 3 assistant used, 1 user known, 1 skipped.
	if c := r.Coverage; c.Files != 1 || c.Read != 8 || c.Interpreted != 6 || c.Ignored != 1 || c.Skipped != 1 {
		t.Errorf("coverage = %+v, want 1 file, 8 read, 6 used, 1 known, 1 skipped", c)
	}

	// A /clear copies agent-a into the next session, which adds a request.
	subs2 := filepath.Join(dir, "p", "s2", "subagents")
	if err := os.MkdirAll(subs2, 0o700); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(dir, "p", "s2.jsonl"), userText("2026-10-06T09:00:00Z", "x"), assistant("2026-10-06T09:00:01Z", "m2", 1, 100, 0, 5))
	write(filepath.Join(subs2, "agent-a.jsonl"),
		sidechain(assistant("2026-10-06T08:01:01Z", "a1", 2, 10_000, 5_000, 5)),
		sidechain(assistant("2026-10-06T08:01:02Z", "a2", 2, 15_000, 3_000, 5)),
		sidechain(assistant("2026-10-06T09:01:00Z", "a3", 2, 20_000, 3_000, 5)),
	)
	convs, err = NewReader().ReadDir(dir, time.Time{})
	if err != nil || len(convs) != 2 {
		t.Fatalf("convs = %+v, err %v", convs, err)
	}
	if got := convs[0].Subagents[0].Requests; len(got) != 2 {
		t.Errorf("s1's agent-a = %+v, want its 2 requests", got)
	}
	if got := convs[1].Subagents[0].Requests; len(got) != 1 || got[0].PromptTokens != 23_002 {
		t.Errorf("s2's copy = %+v, want the added request only", got)
	}
}

func advice(uuid, ts, content string) string {
	return fmt.Sprintf(`{"type":"attachment","uuid":%q,"timestamp":%q,"sessionId":"s1","attachment":{"type":"hook_system_message","content":%q,"hookName":"UserPromptSubmit","hookEvent":"UserPromptSubmit"}}`,
		uuid, ts, content)
}

// stopBlock is the entry Claude Code records when a Stop hook blocks the end of
// a turn with reason.
func stopBlock(uuid, ts, reason string) string {
	return fmt.Sprintf(`{"type":"attachment","uuid":%q,"timestamp":%q,"sessionId":"s1","attachment":{"type":"hook_blocking_error","hookName":"Stop","hookEvent":"Stop","toolUseID":"t1","blockingError":{"blockingError":%q,"command":"/opt/homebrew/bin/jalon hook stop --client claude-code"}}}`,
		uuid, ts, reason)
}

// stopContext is the entry Claude Code records when a Stop hook makes the model
// go on with additional context.
func stopContext(uuid, ts, context string) string {
	return fmt.Sprintf(`{"type":"attachment","uuid":%q,"timestamp":%q,"sessionId":"s1","attachment":{"type":"hook_additional_context","content":[%q],"hookName":"Stop","toolUseID":"t1","hookEvent":"Stop"}}`,
		uuid, ts, context)
}

func TestStopHookContextCountsAsAdvice(t *testing.T) {
	lines := []string{
		humanText("2026-10-06T08:00:00Z", "first"),
		assistant("2026-10-06T08:00:01Z", "m1", 1, 296000, 0, 5),
		stopContext("stop1", "2026-10-06T08:00:02Z", "Jalon: context at 296K tokens. Your answer to the user is done and shown: do not repeat it."),
		stopContext("stop2", "2026-10-06T08:00:03Z", "Jalon: reminder, context at 296K tokens: your reply did not end with the section"),
		stopContext("stop3", "2026-10-06T08:00:03Z", "Another stop hook: tests failed."),
	}
	c, err := NewReader().Read("/p/s1.jsonl", strings.NewReader(strings.Join(lines, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Advices) != 1 || c.Advices[0].UUID != "stop1" {
		t.Fatalf("advices = %+v, want stop1 only", c.Advices)
	}
}

func TestStopHookAdviceCountsAtTheTurnItEnds(t *testing.T) {
	lines := []string{
		humanText("2026-10-06T08:00:00Z", "first"),
		assistant("2026-10-06T08:00:01Z", "m1", 1, 1000, 0, 5),
		humanText("2026-10-06T08:00:02Z", "second"),
		assistant("2026-10-06T08:00:03Z", "m2", 1, 2000, 0, 5),
		assistant("2026-10-06T08:00:04Z", "m3", 1, 296000, 0, 5),
		stopBlock("stop1", "2026-10-06T08:00:05Z", "Jalon: context at 296K tokens. Your answer to the user is done and shown: do not repeat it."),
		assistant("2026-10-06T08:00:06Z", "m4", 1, 297000, 0, 5),
		humanText("2026-10-06T08:00:07Z", "third"),
		assistant("2026-10-06T08:00:08Z", "m5", 1, 298000, 0, 5),
		stopBlock("stop2", "2026-10-06T08:00:09Z", "Jalon: reminder, context at 296K tokens: your reply did not end with the section"),
		stopBlock("stop3", "2026-10-06T08:00:09Z", "Another stop hook: tests failed."),
		`{"type":"attachment","uuid":"stop4","timestamp":"2026-10-06T08:00:09Z","attachment":{"type":"hook_blocking_error","hookEvent":"Stop"}}`,
	}
	r := NewReader()
	c, err := r.Read("/p/s1.jsonl", strings.NewReader(strings.Join(lines, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	// Given at the end of the second turn (index 1), after its three requests.
	if len(c.Advices) != 1 || c.Advices[0].UUID != "stop1" || c.Advices[0].Turn != 1 || c.Advices[0].Request != 3 {
		t.Fatalf("advices = %+v, want stop1 at turn 1 after 3 requests", c.Advices)
	}
	// The reminder, another hook's block and an entry without a reason are known and unused.
	if r.Coverage.Interpreted != 9 || r.Coverage.Ignored != 3 || r.Coverage.Skipped != 0 {
		t.Errorf("coverage = %+v", r.Coverage)
	}
}

func humanText(ts, text string) string {
	return strings.Replace(userText(ts, text), `{"type"`, `{"origin":{"kind":"human"},"type"`, 1)
}

func TestAdviceIsReadOnceAcrossFiles(t *testing.T) {
	lines := []string{
		humanText("2026-10-06T08:00:00Z", "first"),
		assistant("2026-10-06T08:00:01Z", "m1", 1, 1000, 0, 5),
		advice("adv1", "2026-10-06T08:00:02Z", "Jalon: context at 211K tokens, a reset proposal follows the answer."),
		humanText("2026-10-06T08:00:02Z", "second"),
		advice("other", "2026-10-06T08:00:03Z", "Another hook: lint passed."),
		sidechain(advice("side", "2026-10-06T08:00:03Z", "Jalon: context at 300K tokens, a reset proposal follows the answer.")),
		`{"type":"attachment","uuid":"f1","timestamp":"2026-10-06T08:00:03Z","attachment":{"type":"file","filename":"/x","content":{"file":{}}}}`,
		assistant("2026-10-06T08:00:04Z", "m2", 1, 2000, 0, 5),
	}
	r := NewReader()
	first, err := r.Read("/p/s1.jsonl", strings.NewReader(strings.Join(lines, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Advices) != 1 || first.Advices[0].UUID != "adv1" || first.Advices[0].Turn != 1 || first.Advices[0].Request != 1 {
		t.Fatalf("advices = %+v, want adv1 at turn 1 after 1 request", first.Advices)
	}
	// The advice is interpreted; the other hook's message, the sidechain and the
	// file attachment are known and unused, as attachments were before.
	want := Coverage{Files: 1, Read: 8, Interpreted: 5, Ignored: 3}
	if r.Coverage != want {
		t.Errorf("coverage = %+v, want %+v", r.Coverage, want)
	}
	if first.SessionID != "s1" || len(first.Sessions) != 1 || first.Sessions[0] != "s1" {
		t.Errorf("session = %q, %v", first.SessionID, first.Sessions)
	}

	second, err := r.Read("/p/s2.jsonl", strings.NewReader(lines[2]))
	if err != nil || len(second.Advices) != 0 {
		t.Errorf("advice repeated in a resumed file = %+v, err %v, want none", second.Advices, err)
	}
	if r.Coverage.Interpreted != 5 || r.Coverage.Ignored != 4 {
		t.Errorf("coverage = %+v, want the repeated advice ignored", r.Coverage)
	}
}

func TestResumeIsTheFirstHumanPrompt(t *testing.T) {
	path := "/home/me/repo/.jalon/handoffs/2026-10-09-1402-abcd1234-x.md"
	lines := []string{
		userText("2026-10-06T07:59:00Z", "@"+path+" not typed by a person"),
		humanText("2026-10-06T08:00:00Z", "@"+path+" reprends à partir de ce handoff"),
		assistant("2026-10-06T08:00:01Z", "m1", 1, 45000, 0, 5),
	}
	c, err := NewReader().Read("mem", strings.NewReader(strings.Join(lines, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	if c.Resume == nil || c.Resume.Path != path || c.Resume.Turn != 0 || c.Resume.Request != 0 ||
		!c.Resume.Time.Equal(time.Date(2026, 10, 6, 8, 0, 0, 0, time.UTC)) {
		t.Errorf("resume = %+v", c.Resume)
	}

	// /jalon resume <path>, as Claude Code stores a skill command.
	skill := []string{
		humanText("2026-10-06T08:00:00Z", "<command-message>jalon</command-message>\n<command-name>/jalon</command-name>\n<command-args>resume "+path+"</command-args>"),
		assistant("2026-10-06T08:00:01Z", "m1", 1, 45000, 0, 5),
	}
	c, err = NewReader().Read("mem", strings.NewReader(strings.Join(skill, "\n")))
	if err != nil || c.Resume == nil || c.Resume.Path != path {
		t.Errorf("skill resume = %+v, err %v", c.Resume, err)
	}

	// /jalon-resume <path>: the path comes right after <command-args>.
	skill[0] = humanText("2026-10-06T08:00:00Z", "<command-message>jalon-resume</command-message>\n<command-name>/jalon-resume</command-name>\n<command-args>"+path+"</command-args>")
	c, err = NewReader().Read("mem", strings.NewReader(strings.Join(skill, "\n")))
	if err != nil || c.Resume == nil || c.Resume.Path != path {
		t.Errorf("/jalon-resume = %+v, err %v", c.Resume, err)
	}

	// /jalon-resume alone: jalon handoffs prints the handoff it picked.
	printed := func(out string) string {
		return fmt.Sprintf(`{"type":"user","timestamp":"2026-10-06T08:00:02Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":%q}]}}`, out)
	}
	noArg := []string{
		humanText("2026-10-06T08:00:00Z", "<command-message>jalon-resume</command-message>\n<command-name>/jalon-resume</command-name>"),
		assistant("2026-10-06T08:00:01Z", "m1", 1, 45000, 0, 5),
		printed("Folder: /home/me/repo/.jalon/handoffs\nHandoff: 2026-10-09-1402-abcd1234-x.md\nBefore it: none\n"),
		assistant("2026-10-06T08:00:03Z", "m2", 1, 46000, 0, 5),
	}
	c, err = NewReader().Read("mem", strings.NewReader(strings.Join(noArg, "\n")))
	if err != nil || c.Resume == nil || c.Resume.Path != path || c.Resume.Request != 0 {
		t.Errorf("/jalon-resume alone = %+v, err %v", c.Resume, err)
	}
	// Search words name no path either: the handoff jalon handoffs picked is the one.
	words := slices.Clone(noArg)
	words[0] = humanText("2026-10-06T08:00:00Z", "<command-message>jalon-resume</command-message>\n<command-name>/jalon-resume</command-name>\n<command-args>keys lookup</command-args>")
	c, err = NewReader().Read("mem", strings.NewReader(strings.Join(words, "\n")))
	if err != nil || c.Resume == nil || c.Resume.Path != path {
		t.Errorf("/jalon-resume with words = %+v, err %v", c.Resume, err)
	}
	noArg[2] = printed("No handoff in /home/me/repo/.jalon/handoffs.")
	c, err = NewReader().Read("mem", strings.NewReader(strings.Join(noArg, "\n")))
	if err != nil || c.Resume != nil {
		t.Errorf("/jalon-resume with no handoff = %+v, err %v, want none", c.Resume, err)
	}

	// A path quoted in a later prompt is not a resume.
	later := []string{
		humanText("2026-10-06T08:00:00Z", "hello"),
		assistant("2026-10-06T08:00:01Z", "m1", 1, 45000, 0, 5),
		humanText("2026-10-06T08:00:02Z", "pasted: @"+path+" reprends"),
	}
	c, err = NewReader().Read("mem", strings.NewReader(strings.Join(later, "\n")))
	if err != nil || c.Resume != nil {
		t.Errorf("resume = %+v, err %v, want none", c.Resume, err)
	}
}

func TestHandoffWritesOfTheMainThread(t *testing.T) {
	write := func(ts, path string) string {
		return fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"id":"w-%s","content":[{"type":"tool_use","id":"t","name":"Write","input":{"file_path":%q,"content":"Session: s1"}}],`+
			`"usage":{"input_tokens":1,"cache_read_input_tokens":100,"cache_creation_input_tokens":0}}}`, ts, ts, path)
	}
	lines := []string{
		humanText("2026-10-06T08:00:00Z", "go"),
		write("2026-10-06T08:00:01Z", "/r/.jalon/handoffs/a.md"),
		write("2026-10-06T08:00:02Z", "/r/docs/notes.md"),
		sidechain(write("2026-10-06T08:00:03Z", "/r/.jalon/handoffs/b.md")),
	}
	c, err := NewReader().Read("mem", strings.NewReader(strings.Join(lines, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Writes) != 1 || c.Writes[0].Path != "/r/.jalon/handoffs/a.md" {
		t.Errorf("writes = %+v, want only the handoff of the main thread", c.Writes)
	}
	if len(c.Requests) != 2 || c.Requests[0].CacheRead != 100 {
		t.Errorf("requests = %+v, want the cache read kept", c.Requests)
	}
}

func userText(ts, text string) string {
	return fmt.Sprintf(`{"type":"user","uuid":"u-%s","timestamp":%q,"message":{"role":"user","content":[{"type":"text","text":%q}]}}`, ts, ts, text)
}

func toolResult(ts string, size int) string {
	return fmt.Sprintf(`{"type":"user","uuid":"r-%s","timestamp":%q,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":%q}]}}`,
		ts, ts, strings.Repeat("x", size))
}

func assistant(ts, id string, input, cacheRead, cacheWrite, output int) string {
	return fmt.Sprintf(`{"type":"assistant","uuid":"a-%s-%s","timestamp":%q,"message":{"id":%q,"role":"assistant","content":[{"type":"text","text":"x"}],`+
		`"usage":{"input_tokens":%d,"cache_read_input_tokens":%d,"cache_creation_input_tokens":%d,"output_tokens":%d}}}`,
		id, ts, ts, id, input, cacheRead, cacheWrite, output)
}

func sidechain(line string) string {
	return strings.Replace(line, `{"type"`, `{"isSidechain":true,"type"`, 1)
}

// assistantSaying is an assistant request whose message is text.
func assistantSaying(ts, id, text string) string {
	return strings.Replace(assistant(ts, id, 1, 200000, 0, 5), `"text":"x"`, fmt.Sprintf(`"text":%q`, text), 1)
}

func TestAdviceRenderedOrNot(t *testing.T) {
	lines := []string{
		humanText("2026-10-06T08:00:00Z", "first"),
		advice("a1", "2026-10-06T08:00:01Z", "Jalon: context at 296K tokens, a reset proposal follows the answer."),
		assistantSaying("2026-10-06T08:00:02Z", "m1", "Done.\n\n> **Jalon** — Compact: keep the plan."),
		humanText("2026-10-06T08:00:03Z", "second"),
		advice("a2", "2026-10-06T08:00:04Z", "Jalon: context at 310K tokens, a reset proposal follows the answer."),
		// The name in bold within an answer is not the section.
		assistantSaying("2026-10-06T08:00:05Z", "m2", "Done: **Jalon** now counts the floor."),
		// A later advice gets its own section: the one above stays missed.
		humanText("2026-10-06T08:00:06Z", "third"),
		advice("a3", "2026-10-06T08:00:07Z", "Jalon: context at 320K tokens, a reset proposal follows the answer."),
		assistantSaying("2026-10-06T08:00:08Z", "m3", "> **Jalon** — Handoff: write it."),
	}
	c, err := NewReader().Read("/p/s1.jsonl", strings.NewReader(strings.Join(lines, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Advices) != 3 || !c.Advices[0].Rendered || c.Advices[1].Rendered || !c.Advices[2].Rendered {
		t.Errorf("advices = %+v, want the first and third rendered, the second not", c.Advices)
	}
}

// promptContext is the entry Claude Code records for the context a
// UserPromptSubmit hook adds: the prompt hook's instruction, after its advice.
func promptContext(uuid, ts, context string) string {
	return fmt.Sprintf(`{"type":"attachment","uuid":%q,"timestamp":%q,"sessionId":"s1","attachment":{"type":"hook_additional_context","content":[%q],"hookName":"UserPromptSubmit","toolUseID":"t1","hookEvent":"UserPromptSubmit"}}`,
		uuid, ts, context)
}

// proposing is the part of an advice's instruction that names the handoff to
// write, as fillBody in cmd/jalon fills it in.
const proposing = "2. Handoff: write\n   /p/.jalon/handoffs/2026-12-04/1016-yno504jm-<short-slug>.md, in the language the user writes in."

// resumeLines are the lines to copy a model gives once it wrote the handoff.
const resumeLines = "```\n/clear\n/jalon-resume /p/.jalon/handoffs/2026-12-04/1016-yno504jm-dbt-backfill.md\n```"

func TestAdviceShownByItsResetLinesWithoutTheSection(t *testing.T) {
	lines := []string{
		humanText("2026-12-04T09:00:00Z", "first"),
		assistant("2026-12-04T09:00:01Z", "m1", 1, 260000, 0, 5),
		// The stop hook's advice holds its instruction.
		stopContext("s1", "2026-12-04T09:00:02Z", "Jalon: context at 260K tokens. Your answer to the user is done and shown.\n"+proposing),
		assistantSaying("2026-12-04T09:00:03Z", "m2", "Pour repartir d'une session neuve :\n\n"+resumeLines),
		// The prompt hook's advice gives its instruction in the next attachment.
		humanText("2026-12-04T09:10:00Z", "second"),
		advice("p1", "2026-12-04T09:10:01Z", "Jalon: context at 410K tokens, a reset proposal follows the answer."),
		promptContext("p1c", "2026-12-04T09:10:01Z", "Jalon: this conversation holds about 410K tokens.\n"+strings.ReplaceAll(proposing, "1016", "1110")),
		assistantSaying("2026-12-04T09:10:02Z", "m3", "Fait.\n\n"+strings.ReplaceAll(resumeLines, "1016", "1110")),
		// A compact line passes the advice on too.
		humanText("2026-12-04T09:20:00Z", "third"),
		advice("p2", "2026-12-04T09:20:01Z", "Jalon: context at 560K tokens, a reset proposal follows the answer."),
		assistantSaying("2026-12-04T09:20:02Z", "m4", "Fait.\n\n```\n/compact keep the plan; drop the logs\n```"),
		// The path of another handoff is not the one this advice proposed.
		humanText("2026-12-04T09:30:00Z", "fourth"),
		advice("p3", "2026-12-04T09:30:01Z", "Jalon: context at 710K tokens, a reset proposal follows the answer."),
		promptContext("p3c", "2026-12-04T09:30:01Z", strings.ReplaceAll(proposing, "1016", "1130")),
		assistantSaying("2026-12-04T09:30:02Z", "m5", "Done, as the handoff says:\n"+resumeLines),
	}
	c, err := NewReader().Read("/p/s1.jsonl", strings.NewReader(strings.Join(lines, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Advices) != 4 {
		t.Fatalf("advices = %+v, want 4", c.Advices)
	}
	for i, want := range []bool{true, true, true, false} {
		if a := c.Advices[i]; a.Rendered != want || a.Moot {
			t.Errorf("advice %d = %+v, want rendered %v, not moot", i, a, want)
		}
	}
	if got := c.Advices[1].Handoff; got != "2026-12-04/1110-yno504jm" {
		t.Errorf("prompt advice's handoff = %q, want the one its instruction proposed", got)
	}
}

func TestAdviceMootWhenACompactionCameBeforeAnyReply(t *testing.T) {
	boundary := func(uuid, ts string) string {
		return fmt.Sprintf(`{"type":"system","subtype":"compact_boundary","uuid":%q,"timestamp":%q,"compactMetadata":{"trigger":"auto","preTokens":339000}}`, uuid, ts)
	}
	lines := []string{
		humanText("2026-12-01T20:24:00Z", "tu as bien ouvert les pr ?"),
		// Claude Code compacts on the prompt the advice came with.
		advice("a1", "2026-12-01T20:24:36Z", "Jalon: context at 339K tokens, a reset proposal follows the answer."),
		boundary("c1", "2026-12-01T20:24:37Z"),
		assistantSaying("2026-12-01T20:25:00Z", "m1", "Oui."),
		// A reply that ignored the advice before the compaction: missed, not moot.
		humanText("2026-12-01T21:00:00Z", "next"),
		advice("a2", "2026-12-01T21:00:01Z", "Jalon: context at 300K tokens, a reset proposal follows the answer."),
		assistantSaying("2026-12-01T21:00:02Z", "m2", "Done."),
		boundary("c2", "2026-12-01T21:10:00Z"),
		// Claude Code's own "Prompt is too long", with no usage, is no reply.
		humanText("2026-12-01T22:00:00Z", "again"),
		advice("a3", "2026-12-01T22:00:01Z", "Jalon: context at 900K tokens, a reset proposal follows the answer."),
		strings.Replace(assistantSaying("2026-12-01T22:00:02Z", "m3", "Prompt is too long"), `"input_tokens":1,"cache_read_input_tokens":200000`, `"input_tokens":0,"cache_read_input_tokens":0`, 1),
		boundary("c3", "2026-12-01T22:01:00Z"),
		// A compaction stamped at the advice's time makes it moot, whatever reply follows.
		humanText("2026-12-01T23:00:00Z", "last"),
		advice("a4", "2026-12-01T23:00:01Z", "Jalon: context at 400K tokens, a reset proposal follows the answer."),
		boundary("c4", "2026-12-01T23:00:01Z"),
		assistantSaying("2026-12-01T23:00:02Z", "m4", "> **Jalon** — Compact: keep the plan."),
	}
	c, err := NewReader().Read("/p/s1.jsonl", strings.NewReader(strings.Join(lines, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Advices) != 4 {
		t.Fatalf("advices = %+v, want 4", c.Advices)
	}
	for i, moot := range []bool{true, false, true, true} {
		if a := c.Advices[i]; a.Moot != moot || a.Rendered {
			t.Errorf("advice %d = %+v, want moot %v, not rendered", i, a, moot)
		}
	}
}

func TestHasCompactLine(t *testing.T) {
	for text, want := range map[string]bool{
		"/compact":                        true,
		"```\n/compact focus on X\n```":   true,
		"  /compact\tkeep the plan":       true,
		"/compaction is what Claude does": false,
		"/compact_boundary marks it":      false,
		"run /compact later":              false,
	} {
		if got := hasCompactLine(text); got != want {
			t.Errorf("hasCompactLine(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestAdviceShownByAPathAfterAPlainReply(t *testing.T) {
	lines := []string{
		humanText("2026-12-04T10:10:00Z", "second"),
		advice("p1", "2026-12-04T10:10:01Z", "Jalon: context at 410K tokens, a reset proposal follows the answer."),
		promptContext("p1c", "2026-12-04T10:10:01Z", strings.ReplaceAll(proposing, "1016", "1110")),
		// Text answered it first: only a message that may give the advice is read after.
		assistantSaying("2026-12-04T10:10:02Z", "m1", "Je regarde."),
		assistantSaying("2026-12-04T10:10:03Z", "m2", "Fait.\n\n"+strings.ReplaceAll(resumeLines, "1016", "1110")),
	}
	c, err := NewReader().Read("/p/s1.jsonl", strings.NewReader(strings.Join(lines, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Advices) != 1 || !c.Advices[0].Rendered {
		t.Errorf("advices = %+v, want one rendered", c.Advices)
	}
}

func TestAdviceKeepsTheHandoffItProposed(t *testing.T) {
	lines := []string{
		humanText("2026-12-04T10:10:00Z", "second"),
		advice("p1", "2026-12-04T10:10:01Z", "Jalon: context at 410K tokens, a reset proposal follows the answer."),
		promptContext("p1c", "2026-12-04T10:10:01Z", strings.ReplaceAll(proposing, "1016", "1110")),
		// A later prompt's context naming another handoff, before any reply.
		humanText("2026-12-04T10:10:02Z", "and the tests?"),
		promptContext("p2c", "2026-12-04T10:10:02Z", strings.ReplaceAll(proposing, "1016", "1130")),
	}
	c, err := NewReader().Read("/p/s1.jsonl", strings.NewReader(strings.Join(lines, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Advices) != 1 || c.Advices[0].Handoff != "2026-12-04/1110-yno504jm" {
		t.Errorf("advices = %+v, want the handoff 2026-12-04/1110-yno504jm", c.Advices)
	}
}

func TestAdviceHandoffReadFromABlockingError(t *testing.T) {
	// Before 0.5.0 the stop hook blocked with its advice as the reason.
	lines := []string{
		humanText("2026-12-04T09:00:00Z", "first"),
		assistant("2026-12-04T09:00:01Z", "m1", 1, 260000, 0, 5),
		stopBlock("s1", "2026-12-04T09:00:02Z", "Jalon: context at 260K tokens. Your answer to the user is done and shown.\n"+proposing),
		assistantSaying("2026-12-04T09:00:03Z", "m2", resumeLines),
	}
	c, err := NewReader().Read("/p/s1.jsonl", strings.NewReader(strings.Join(lines, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Advices) != 1 || c.Advices[0].Handoff != "2026-12-04/1016-yno504jm" || !c.Advices[0].Rendered {
		t.Errorf("advices = %+v, want its handoff read and the advice rendered", c.Advices)
	}
}

func TestAdviceRenderedInTheTurnAfterIt(t *testing.T) {
	// A prompt typed while the model answers is recorded as its own turn before
	// the advice, so the reply holding the section comes in the next turn.
	lines := []string{
		humanText("2026-10-06T08:00:00Z", "first"),
		assistant("2026-10-06T08:00:01Z", "m1", 1, 290000, 0, 5),
		userText("2026-10-06T08:00:02Z", "and the tests?"),
		assistant("2026-10-06T08:00:03Z", "m2", 1, 295000, 0, 5),
		advice("a1", "2026-10-06T08:00:04Z", "Jalon: context at 296K tokens, a reset proposal follows the answer."),
		assistantSaying("2026-10-06T08:00:05Z", "m3", "Fait.\n\n> **Jalon** — Handoff: write it."),
	}
	c, err := NewReader().Read("/p/s1.jsonl", strings.NewReader(strings.Join(lines, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Advices) != 1 || !c.Advices[0].Rendered {
		t.Errorf("advices = %+v, want the advice shown", c.Advices)
	}
}

func TestAskedHandoffIsNotAnAdvice(t *testing.T) {
	lines := []string{
		humanText("2026-10-06T08:00:00Z", "/jalon-handoff"),
		advice("h1", "2026-10-06T08:00:01Z", "Jalon: handoff asked at 120K tokens."),
		assistant("2026-10-06T08:00:02Z", "m1", 1, 120000, 0, 5),
	}
	c, err := NewReader().Read("/p/s1.jsonl", strings.NewReader(strings.Join(lines, "\n")))
	if err != nil || len(c.Advices) != 0 {
		t.Errorf("advices = %+v, %v, want none", c.Advices, err)
	}
}

// The advise command's message carries its own prefix too: adviseAskedPrefix
// in cmd/jalon, which is not advisor.MessagePrefix.
func TestAskedAdviceIsNotAnAdvice(t *testing.T) {
	lines := []string{
		humanText("2026-10-06T08:00:00Z", "/jalon-advise"),
		advice("a1", "2026-10-06T08:00:01Z", "Jalon: advice asked at 120K tokens."),
		assistant("2026-10-06T08:00:02Z", "m1", 1, 120000, 0, 5),
	}
	c, err := NewReader().Read("/p/s1.jsonl", strings.NewReader(strings.Join(lines, "\n")))
	if err != nil || len(c.Advices) != 0 {
		t.Errorf("advices = %+v, %v, want none", c.Advices, err)
	}
}

func TestStartOf(t *testing.T) {
	for _, tc := range []struct {
		in   string
		n    int
		want string
	}{
		{"fix\n  the  bug", 100, "fix the bug"},
		{"<ide_opened_file>The user opened a.go</ide_opened_file>\nwhy?", 100, "why?"},
		{"see <pasted_content id=\"1\">long\nlog</pasted_content id=\"1\"> here", 100, "see [pasted] here"},
		{"<command-message>review</command-message>\n<command-name>/review</command-name>\n<command-args>the diff</command-args>", 100, "/review the diff"},
		{"abcdef", 3, "abc…"},
	} {
		if got := startOf(tc.in, tc.n); got != tc.want {
			t.Errorf("startOf(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// tools.jsonl is a short session built for the tool-output reader: a large
// Read, a large Bash whose command spans lines, two small calls answered
// together in one entry, an MCP call, a result whose tool_use is absent, and a
// subagent's result larger than all of them.

// toolsFixture is the content of each message of tools.jsonl, in file order.
func toolsFixture(t *testing.T) []json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "tools.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var out []json.RawMessage
	for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
		var e struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal(line, &e); err != nil {
			t.Fatal(err)
		}
		out = append(out, e.Message.Content)
	}
	return out
}

func TestReadToolsFixture(t *testing.T) {
	r := NewReader()
	c := readFixture(t, r, "tools.jsonl")
	// The subagent's entry is read and ignored: a sidechain is not the main
	// conversation.
	want := Coverage{Files: 1, Read: 12, Interpreted: 11, Ignored: 1, Skipped: 0}
	if r.Coverage != want {
		t.Errorf("coverage = %+v, want %+v", r.Coverage, want)
	}
	if len(c.Turns) != 1 || c.Human != 1 {
		t.Errorf("turns = %d, human = %d, want 1 and 1", len(c.Turns), c.Human)
	}
}

// The two results that arrive together are sized apart: the entry's own length
// is their sum plus the array around them.
func TestToolResultsSizeEachBlock(t *testing.T) {
	entry := toolsFixture(t)[6]
	got := ToolResults(entry)
	if len(got) != 2 {
		t.Fatalf("results = %+v, want 2", got)
	}
	if got[0].ID != "toolu_grep" || got[1].ID != "toolu_read_small" {
		t.Errorf("ids = %q and %q", got[0].ID, got[1].ID)
	}
	if got[0].Bytes == got[1].Bytes {
		t.Errorf("both sized %d: each block must be sized by its own content", got[0].Bytes)
	}
	if sum := got[0].Bytes + got[1].Bytes; sum >= len(entry) {
		t.Errorf("sizes sum to %d, the entry is %d: the entry's length is not one result's size", sum, len(entry))
	}
}

func TestToolCallsNameAndTarget(t *testing.T) {
	f := toolsFixture(t)
	tests := []struct {
		name         string
		entry        int
		tool, target string
	}{
		{"read", 1, "Read", "/src/internal/parser/parser.go"},
		{"bash", 3, "Bash", "go vet ./... && go test ./... \\ -count=1"},
		{"mcp", 7, "mcp__context7__get-library-docs", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ToolCalls(f[tt.entry])
			if len(got) != 1 {
				t.Fatalf("calls = %+v, want 1", got)
			}
			if got[0].Tool != tt.tool || got[0].Target != tt.target {
				t.Errorf("tool = %q, target = %q, want %q and %q", got[0].Tool, got[0].Target, tt.tool, tt.target)
			}
		})
	}
	// The two calls of one step keep their own ids and targets.
	if got := ToolCalls(f[5]); len(got) != 2 || got[0].Target != "scanTail" || got[1].Target != "/src/go.mod" {
		t.Errorf("parallel calls = %+v", got)
	}
}

// The target goes into an instruction: it is one line, and bounded.
func TestToolCallTargetIsOneBoundedLine(t *testing.T) {
	long := "/src/" + strings.Repeat("deep/", 40) + "file.go"
	raw := json.RawMessage(`[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"first line\nsecond line\n  third"}},` +
		`{"type":"tool_use","id":"t2","name":"Read","input":{"file_path":` + strconv.Quote(long) + `}}]`)
	for _, got := range ToolCalls(raw) {
		if strings.ContainsAny(got.Target, "\n\r") {
			t.Errorf("target %q holds a line break", got.Target)
		}
		if n := len([]rune(got.Target)); n > targetRunes+1 {
			t.Errorf("target is %d runes, want at most %d", n, targetRunes+1)
		}
	}
	if got := ToolCalls(raw); got[0].Target != "first line second line third" {
		t.Errorf("command target = %q, want the lines joined", got[0].Target)
	}
}

// The entries Claude Code writes before a conversation's first request: the
// attachments rendered into its messages, the prompt, the request's shape and
// message blobs, and the api-request entry that names them.
var startLines = map[string]string{
	"hook":     `{"type":"attachment","uuid":"h1","timestamp":"2026-10-06T08:00:00Z","attachment":{"type":"hook_success","hookName":"SessionStart:startup","hookEvent":"SessionStart","content":"xxxx"},"rendered":[{"content":"xxxx"}]}`,
	"skills":   `{"type":"attachment","uuid":"h2","timestamp":"2026-10-06T08:00:00Z","attachment":{"type":"skill_listing","content":"xxxxxxxx"},"rendered":[{"content":"xxxxxxxxxxxxxxxxxxxx"}]}`,
	"agents":   `{"type":"attachment","uuid":"h3","timestamp":"2026-10-06T08:00:00Z","attachment":{"type":"agent_listing_delta"},"rendered":[{"content":"xxxxxxxxxx"}]}`,
	"deferred": `{"type":"attachment","uuid":"h4","timestamp":"2026-10-06T08:00:00Z","attachment":{"type":"deferred_tools_delta","addedNames":["a","b"]},"rendered":[{"content":"a\nb"}]}`,
	"mcp":      `{"type":"attachment","uuid":"h5","timestamp":"2026-10-06T08:00:00Z","attachment":{"type":"mcp_instructions_delta","addedNames":["one","two"],"addedBlocks":["## one\nxxxxxx","## two\nxx"]},"rendered":[{"content":"heading\n## one\nxxxxxx\n## two\nxx"}]}`,
	"instr":    `{"type":"attachment","uuid":"h6","timestamp":"2026-10-06T08:00:00Z","attachment":{"type":"instructions","files":[{"path":"/p/CLAUDE.md","type":"Project","content":"xxxxxxxxxx"},{"path":"/m/MEMORY.md","type":"AutoMem","content":"éé"}]},"rendered":[{"content":[{"type":"text","text":"xxxxxxxxxx"},{"type":"text","text":"éé"}]}]}`,
	"env":      `{"type":"attachment","uuid":"h7","timestamp":"2026-10-06T08:00:00Z","attachment":{"type":"environment"},"rendered":[{"content":"xxx"}]}`,
	"snapshot": `{"type":"attachment","uuid":"h8","timestamp":"2026-10-06T08:00:00Z","attachment":{"type":"prompt_snapshot","systemPrompt":["xxxx"]}}`,
	"shape":    `{"type":"api-request-shape","shapeHash":"s1","shape":{"system":[{"type":"text","text":"xxxx"}],"tools":[{"name":"Bash","description":"xx"},{"name":"Unused","description":"xxxxxxxxxxxx"}]}}`,
	"blob1":    `{"type":"api-request-blob","hash":"b1","message":{"role":"user","content":"xxxx"}}`,
	"blob2":    `{"type":"api-request-blob","hash":"b2","message":{"role":"system","content":"xxxxxxxx"}}`,
	"request":  `{"type":"api-request","id":"r1","shapeHash":"s1","keep":0,"tail":["b1","b2"]}`,
	"bash":     `{"type":"assistant","uuid":"a2","timestamp":"2026-10-06T08:00:02Z","message":{"id":"m1","role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}}],"usage":{"input_tokens":1,"cache_read_input_tokens":0,"cache_creation_input_tokens":900,"output_tokens":5}}}`,
	"later":    `{"type":"attachment","uuid":"h9","timestamp":"2026-10-06T08:00:03Z","attachment":{"type":"hook_success","hookName":"PostToolUse:Bash","content":"x"},"rendered":[{"content":"xxxxxxxxxxxxxxxxxxxx"}]}`,
}

// runes is the size the reader gives a part: the characters of its JSON.
func runes(t *testing.T, line, field string) int {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &m); err != nil {
		t.Fatal(err)
	}
	return len([]rune(string(m[field])))
}

func TestStartOfTheFirstRequest(t *testing.T) {
	lines := maps.Clone(startLines)
	lines["prompt"] = humanText("2026-10-06T08:00:01Z", "first")
	var shape struct {
		Shape struct {
			System json.RawMessage   `json:"system"`
			Tools  []json.RawMessage `json:"tools"`
		} `json:"shape"`
	}
	if err := json.Unmarshal([]byte(lines["shape"]), &shape); err != nil {
		t.Fatal(err)
	}
	shapeParts := []Part{{PartSystem, "", len(shape.Shape.System)},
		{PartTool, "Bash", len(shape.Shape.Tools[0])}, {PartTool, "Unused", len(shape.Shape.Tools[1])}}
	request := shapeParts[0].Chars + shapeParts[1].Chars + shapeParts[2].Chars +
		runes(t, lines["blob1"], "message") + runes(t, lines["blob2"], "message")
	rendered := func(name string) int { return runes(t, lines[name], "rendered") }
	hook := Part{PartHook, "SessionStart:startup", rendered("hook")}
	env := Part{PartOther, "environment", rendered("env")}
	// The memory is its file's content, "éé" with its quotes: 4 characters.
	all := append([]Part{
		hook,
		{PartSkills, "", rendered("skills")},
		{PartAgents, "", rendered("agents")},
		{PartDeferred, "", rendered("deferred")},
		{PartMCP, "one", len(`"## one\nxxxxxx"`)},
		{PartMCP, "two", len(`"## two\nxx"`)},
		{PartMemory, "", 4},
		{PartInstructions, "", rendered("instr") - 4},
		env,
		{PartPrompt, "", runes(t, lines["prompt"], "message")},
	}, shapeParts...)

	tests := []struct {
		name  string
		lines []string
		chars int
		parts []Part
	}{
		// What comes after the request, as a later hook's output, is left out.
		{"the request and its parts", []string{"hook", "skills", "agents", "deferred", "mcp", "instr", "env", "snapshot",
			"prompt", "shape", "blob1", "blob2", "request", "bash", "later"}, request, all},
		{"a blob missing", []string{"hook", "shape", "blob1", "request", "bash"}, 0, append([]Part{hook}, shapeParts...)},
		// An older transcript holds no request: its answer ends the first request.
		{"no request entry", []string{"hook", "env", "bash", "later"}, 0, []Part{hook, env}},
	}
	byName := func(a, b Part) int { return strings.Compare(a.Kind+a.Name, b.Kind+b.Name) }
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var text []string
			for _, l := range tt.lines {
				text = append(text, lines[l])
			}
			r := NewReader()
			c, err := r.Read("/p/s1.jsonl", strings.NewReader(strings.Join(text, "\n")))
			if err != nil {
				t.Fatal(err)
			}
			if c.Start.Chars != tt.chars {
				t.Errorf("request = %d characters, want %d", c.Start.Chars, tt.chars)
			}
			slices.SortFunc(c.Start.Parts, byName)
			slices.SortFunc(tt.parts, byName)
			if !slices.Equal(c.Start.Parts, tt.parts) {
				t.Errorf("parts =\n%+v\nwant\n%+v", c.Start.Parts, tt.parts)
			}
			if !maps.Equal(c.Calls, map[string]int{"Bash": 1}) {
				t.Errorf("calls = %v, want one Bash", c.Calls)
			}
			if r.Coverage.Skipped != 0 {
				t.Errorf("coverage = %+v", r.Coverage)
			}
		})
	}
}

func TestToolCallsCountOnceAcrossFiles(t *testing.T) {
	r := NewReader()
	for _, name := range []string{"/p/s1.jsonl", "/p/s2.jsonl"} {
		c, err := r.Read(name, strings.NewReader(humanText("2026-10-06T08:00:01Z", "first")+"\n"+startLines["bash"]))
		if err != nil {
			t.Fatal(err)
		}
		if want := map[string]int{"Bash": 1}; name == "/p/s1.jsonl" && !maps.Equal(c.Calls, want) || name == "/p/s2.jsonl" && len(c.Calls) != 0 {
			t.Errorf("%s: calls = %v", name, c.Calls)
		}
	}
}
