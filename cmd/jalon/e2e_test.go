//go:build e2e

// Integration tests with the real Claude Code: claude -p runs Jalon's hooks
// against a fake Messages API that reports scripted context sizes, so the
// tests check Jalon's contract with the client (hook input and output, the
// transcript fields it reads) with no model, no key and no network beyond
// localhost. Run with: go test -tags e2e ./cmd/jalon
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/a-lafon/jalon/internal/client"
	"github.com/a-lafon/jalon/internal/client/claudecode"
)

// growing is a script whose context grows by 100K tokens a request from 121K,
// every reply ending with a Jalon section.
func growing(n int, fiveMin bool) []step {
	s := make([]step, n)
	for i := range s {
		s[i] = step{size: 121_000 + 100_000*i, fiveMin: fiveMin, section: true}
	}
	return s
}

// holding is how many of reqs contain s.
func holding(reqs []string, s string) int {
	n := 0
	for _, r := range reqs {
		if strings.Contains(r, s) {
			n++
		}
	}
	return n
}

func TestE2EAdviceReachesTheModel(t *testing.T) {
	for name, lifetime := range map[string]string{
		"one-hour cache":    "the prompt cache keeps this context for an hour",
		"five-minute cache": "the prompt cache keeps this context for 5 minutes",
	} {
		t.Run(name, func(t *testing.T) {
			// Given a typed session whose context grows 100K a request from 121K
			c := newClaude(t, true, growing(3, strings.Contains(lifetime, "5 minutes"))...)
			c.run("first")
			if second := c.run("second " + programMark); holding(second, "Jalon:") > 0 {
				t.Error("the second prompt, below the threshold, got Jalon's text")
			}
			// When the third prompt comes 100K above the floor, past advise_tokens
			third := c.run("third")
			// Then its request holds the advice and the cache lifetime, and nothing else follows
			for _, want := range []string{"Jalon: this conversation holds about 221K tokens", lifetime} {
				if holding(third, want) == 0 {
					t.Errorf("no request of the third prompt holds %q", want)
				}
			}
			// The reply ended with the section: the stop hook lets the turn end.
			if holding(third, reminderPrefix) > 0 {
				t.Errorf("the stop hook reminded although the reply had the section")
			}
			if st := c.state(); st["last_advised"] != float64(221_000) || st["proposed"] == nil {
				t.Errorf("state = %v", st)
			}
			for _, p := range []string{".jalon/handoffs", ".jalon/.gitignore"} {
				if _, err := os.Stat(filepath.Join(c.project, p)); err != nil {
					t.Errorf("%s: %v", p, err)
				}
			}
		})
	}
}

func TestE2EProgramSessionIsNeverAdvised(t *testing.T) {
	// Given a session only claude -p drives, past the threshold from its third prompt
	c := newClaude(t, false, growing(3, false)...)
	// When each prompt is sent, then none of its requests holds Jalon's text
	for _, prompt := range []string{"first", "second", "third"} {
		if holding(c.run(prompt), "Jalon:") > 0 {
			t.Errorf("prompt %q got Jalon's text in a session no person typed in", prompt)
		}
	}
}

func TestE2EStopHookRemindsOnce(t *testing.T) {
	// Given a typed session advised at its third prompt, whose reply lacks the section
	c := newClaude(t, true, step{size: 121_000}, step{size: 221_000}, step{size: 222_000}, step{size: 223_000, section: true})
	c.run("first")
	c.run("second " + programMark)
	// When the third turn ends, then the stop hook blocks it once with the reminder
	if n := holding(c.run("third"), reminderPrefix); n != 1 {
		t.Errorf("%d requests of the third prompt hold the reminder, want 1", n)
	}
}

func TestE2EWriteBackNote(t *testing.T) {
	// Given a typed session advised at its third prompt, and the handoff written
	// at the proposed name, as the model would
	c := newClaude(t, true, growing(2, false)...)
	c.run("first")
	c.run("second " + programMark)
	c.run("third")
	proposed, _ := c.state()["proposed"].(string)
	if proposed == "" {
		t.Fatal("no handoff name proposed")
	}
	handoff := filepath.Join(c.project, ".jalon", "handoffs", proposed+"-plan.md")
	if err := os.MkdirAll(filepath.Dir(handoff), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(handoff, []byte("Session: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// When the next prompt comes, then its request holds the write-back note
	if holding(c.run("fourth"), "Jalon: the handoff "+handoff+" was written at the last advice") == 0 {
		t.Errorf("the fourth prompt got no write-back note for %s", handoff)
	}
	// When the conversation is compacted, then the note stops: the advice is moot
	c.run("/compact")
	// As a program's prompt, so the stop hook cannot advise it: the note comes
	// from the prompt hook, which acts on it all the same.
	if holding(c.run("fifth "+programMark), "Jalon:") > 0 {
		t.Error("the prompt after the compaction got Jalon's text")
	}
}

// The defect this guards: between the compaction and the next typed prompt no
// size is recorded, and the context regrows past half of what it was, so the
// size test alone keeps the stale advice and the note with it.
func TestE2ECompactionSeenWithoutATypedPrompt(t *testing.T) {
	// Given a typed session advised at its third prompt, with the handoff written
	c := newClaude(t, true, step{size: 121_000, section: true}, step{size: 221_000, section: true},
		step{size: 221_000, section: true}, step{size: 221_000, section: true}, step{size: 150_000, section: true})
	c.run("first")
	c.run("second " + programMark)
	c.run("third")
	proposed, _ := c.state()["proposed"].(string)
	if proposed == "" {
		t.Fatal("no handoff name proposed")
	}
	handoff := filepath.Join(c.project, ".jalon", "handoffs", proposed+"-plan.md")
	if err := os.MkdirAll(filepath.Dir(handoff), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(handoff, []byte("Session: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// When the user compacts and a turn no person typed regrows the context past
	// half of what it was, before the next typed prompt
	c.run("/compact")
	c.run("<task-notification>the background build finished</task-notification> " + programMark)
	reqs := c.run("fourth")
	// Then the compaction was recognised all the same: the advice is cleared and
	// the note stops
	if st := c.state(); st["last_advised"] != float64(0) {
		t.Errorf("state = %v, want last_advised back at 0", st)
	}
	if holding(reqs, "was written at the last advice") > 0 {
		t.Error("the prompt after the compaction got the write-back note")
	}
}

func TestE2ETranscriptFieldsJalonReads(t *testing.T) {
	// Given one prompt answered with 121K of context written to the 5-minute cache
	c := newClaude(t, true, step{size: 121_000, fiveMin: true})
	c.run("first")
	// When Jalon's adapter reads the transcript Claude Code wrote, then the fields
	// it needs are there and give that size and lifetime
	raw, err := os.ReadFile(c.transcript())
	if err != nil {
		t.Fatal(err)
	}
	var assistant, prompt bool
	for _, line := range strings.Split(string(raw), "\n") {
		var e struct {
			Type      string           `json:"type"`
			Sidechain *bool            `json:"isSidechain"`
			PromptID  string           `json:"promptId"`
			Message   *json.RawMessage `json:"message"`
		}
		if json.Unmarshal([]byte(line), &e) != nil || e.Message == nil {
			continue
		}
		switch {
		case e.Type == "assistant" && e.Sidechain != nil && strings.Contains(string(*e.Message), `"cache_creation":{`):
			assistant = true
		case e.Type == "user" && e.PromptID != "":
			prompt = true
		}
	}
	if !assistant || !prompt {
		t.Errorf("assistant entry with isSidechain and usage.cache_creation: %v; user entry with promptId: %v", assistant, prompt)
	}
	tail := claudecode.Adapter{}.ReadTail(client.Prompt{Ref: c.transcript()}, "", false, false, "")
	if tail.Size != 121_000 || tail.CacheTTL != 5*time.Minute {
		t.Errorf("adapter read size %d, lifetime %v; want 121000, 5m", tail.Size, tail.CacheTTL)
	}
}

func TestE2EAdviseCommand(t *testing.T) {
	// Given a typed session at 121K, below the threshold, with Jalon's skills installed
	c := newClaude(t, true, step{size: 121_000}, step{size: 122_000, section: true})
	skills, err := claudecode.Adapter{}.Skills(jalonBin)
	if err != nil {
		t.Fatal(err)
	}
	for _, sk := range skills {
		path := filepath.Join(c.home, ".claude", "skills", filepath.Base(filepath.Dir(sk.Path)), "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, sk.Content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c.run("first")
	// When the user types /jalon-advise, then its request holds the skill's body,
	// the hook's instruction and the handoff folder, so option 2 can be written
	reqs := c.run("/jalon-advise")
	for _, want := range []string{"Jalon's prompt hook answers this command", "Jalon: the user typed /jalon-advise", filepath.Join(c.project, ".jalon", "handoffs") + "/"} {
		if holding(reqs, want) == 0 {
			t.Errorf("no request of /jalon-advise holds %q", want)
		}
	}
	// And it forces no option, unlike /jalon-handoff: the three are offered
	for _, want := range []string{"1. New session:", "2. Handoff:", "3. Compact:"} {
		if holding(reqs, want) == 0 {
			t.Errorf("no request of /jalon-advise holds %q", want)
		}
	}
	if n := holding(reqs, "Recommend option 2"); n != 0 {
		t.Errorf("%d requests of /jalon-advise recommend an option", n)
	}
	if st := c.state(); st["proposed"] == nil || st["last_advised"] != float64(121_000) {
		t.Errorf("state = %v", st)
	}
}

func TestE2EHandoffCommand(t *testing.T) {
	// Given a typed session at 121K, below the threshold, with Jalon's skills installed
	c := newClaude(t, true, step{size: 121_000}, step{size: 122_000, section: true})
	skills, err := claudecode.Adapter{}.Skills(jalonBin)
	if err != nil {
		t.Fatal(err)
	}
	for _, sk := range skills {
		path := filepath.Join(c.home, ".claude", "skills", filepath.Base(filepath.Dir(sk.Path)), "SKILL.md")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, sk.Content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c.run("first")
	// When the user types /jalon-handoff, then its request holds the skill's body
	// and the hook's instruction, with the handoff's path in the project
	reqs := c.run("/jalon-handoff the parser")
	for _, want := range []string{"Jalon's prompt hook answers this command", "Jalon: the user typed /jalon-handoff", filepath.Join(c.project, ".jalon", "handoffs") + "/"} {
		if holding(reqs, want) == 0 {
			t.Errorf("no request of /jalon-handoff holds %q", want)
		}
	}
	if st := c.state(); st["proposed"] == nil || st["last_advised"] != float64(121_000) {
		t.Errorf("state = %v", st)
	}
}

// TestE2EAdviceNamesTheBiggestOutputs drives a typed session whose turns hold
// a real Read and a real Bash, run by the client itself, and checks the advice
// that reaches the model names both with their targets, the larger first.
func TestE2EAdviceNamesTheBiggestOutputs(t *testing.T) {
	// Given a typed session at 121K whose first turn reads a 24 KB file and
	// runs a command printing 8 KB, then grows past the threshold
	c := newClaude(t, true,
		step{size: 121_000, tool: &toolCall{name: "Read", input: map[string]any{"file_path": "{project}/big.txt"}}},
		step{size: 121_000, tool: &toolCall{name: "Bash", input: map[string]any{"command": "cat notes.txt"}}},
		step{size: 121_000},
		step{size: 221_000},
		step{size: 321_000, section: true})
	c.allowed = "Read,Bash"
	write := func(name string, lines, width int) {
		body := strings.Repeat(strings.Repeat("x", width)+"\n", lines)
		if err := os.WriteFile(filepath.Join(c.project, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("big.txt", 200, 120)
	write("notes.txt", 80, 100)
	c.run("first")
	c.run("second " + programMark)

	// When the third prompt crosses the threshold
	third := c.run("third")

	// Then the instruction names both tools with their targets, as estimates
	for _, want := range []string{
		"their sizes estimated from",
		"- Read " + filepath.Join(c.project, "big.txt") + ", about ",
		"- Bash cat notes.txt, about ",
	} {
		if holding(third, want) == 0 {
			t.Errorf("no request of the third prompt holds %q", want)
		}
	}
	// And the larger one comes first.
	for _, req := range third {
		read := strings.Index(req, "- Read "+filepath.Join(c.project, "big.txt"))
		bash := strings.Index(req, "- Bash cat notes.txt")
		if read >= 0 && bash >= 0 && read > bash {
			t.Error("the smaller Bash result is listed before the larger Read")
		}
	}
}

func TestE2ESubagentGetsTheAdviceOnceAtTheCrossing(t *testing.T) {
	// Given a session whose first reply launches a subagent that starts at 30K,
	// with the subagent hook installed and turned on
	bash := func(cmd string) *toolCall {
		return &toolCall{name: "Bash", input: map[string]any{"command": cmd}}
	}
	c := newClaude(t, false,
		step{size: 30_000, tool: &toolCall{name: "Agent", input: map[string]any{
			"description": "probe", "prompt": "run true", "subagent_type": "general-purpose", "run_in_background": false}}},
		step{size: 30_000, tool: bash("true")},
		// Claude Code writes a subagent's transcript with a lag: a tool that runs
		// for a while, as real ones do, lets the request before it reach the file.
		step{size: 100_000, tool: bash("sleep 2")},
		step{size: 105_000, tool: bash("true")},
		step{size: 106_000},
		step{size: 31_000})
	c.allowed = "Agent,Bash"
	// Claude Code 2.1.301 asks a classifier model whether the Agent call is
	// safe: two requests the script does not hold, and the call is refused. The
	// tools here are scripted and the home is a temporary one.
	c.mode = "bypassPermissions"
	if err := os.WriteFile(filepath.Join(c.home, ".jalon", "config.yaml"),
		[]byte("context:\n  advise_tokens: 50000\n  advise_step_tokens: 50000\n  subagent_advice: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	b, _ := os.ReadFile(c.settings)
	if err := json.Unmarshal(b, &settings); err != nil {
		t.Fatal(err)
	}
	settings["hooks"].(map[string]any)["PostToolUse"] = []any{map[string]any{"hooks": []any{map[string]any{
		"type": "command", "command": "'" + jalonBin + "' hook subagent"}}}}
	b, _ = json.Marshal(settings)
	if err := os.WriteFile(c.settings, b, 0o600); err != nil {
		t.Fatal(err)
	}

	// When the subagent's context grows 70K above its first request
	reqs := c.run("go")

	// Then the subagent's requests after that tool call hold the advice, once,
	// and no other request does
	const advice = "this subagent's context holds about 100K tokens, 70K above its first request"
	if len(reqs) != 6 {
		t.Fatalf("%d requests, want 6", len(reqs))
	}
	for i, req := range reqs {
		want := 0
		if i == 3 || i == 4 {
			want = 1
		}
		if n := strings.Count(req, advice); n != want {
			t.Errorf("request %d holds the advice %d times, want %d", i+1, n, want)
		}
	}
}
