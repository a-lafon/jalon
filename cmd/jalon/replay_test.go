package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/a-lafon/jalon/internal/ctxreport"
)

func TestGoldenReplay(t *testing.T) {
	ps := []ctxreport.ReplayProject{
		{Root: "/work/b", Conversations: 2},
		{Root: "/work/a", Folder: true, Conversations: 4, Pointers: []int{1, 3, 8}, Handoffs: []int{1, 2, 2}, Stale: 3,
			Files: map[string]int{"README.md": 7, "internal/a.go": 2, "docs/b.md": 2, "cmd/c.go": 1}},
		{Root: "/work/c", Folder: true, Conversations: 1},
	}
	var out bytes.Buffer
	printReplay(&out, ps)
	checkGolden(t, "context-report-replay.golden", out.String())

	out.Reset()
	printReplay(&out, nil)
	checkGolden(t, "context-report-replay-empty.golden", out.String())
}

// fileLine is an assistant message of a conversation in cwd that calls tool on
// path.
func fileLine(at time.Time, cwd, tool, path string) string {
	return fmt.Sprintf(`{"type":"assistant","uuid":"f%d","timestamp":%q,"cwd":%q,"message":{"id":"f%d","content":[{"type":"tool_use","id":"t","name":%q,"input":{"file_path":%q}}],`+
		`"usage":{"input_tokens":5,"cache_read_input_tokens":1000,"cache_creation_input_tokens":0}}}`, at.UnixNano(), ts(at), cwd, at.UnixNano(), tool, path)
}

func TestContextReportReplaysTheHandoffsOfOtherThreads(t *testing.T) {
	now := time.Now().Truncate(time.Minute)
	root := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	written := now.Add(-3 * time.Hour)
	day := filepath.Join(root, ".jalon", "handoffs", written.Format("2006-01-02"))
	if err := os.MkdirAll(day, 0o700); err != nil {
		t.Fatal(err)
	}
	text := "Session: other\n\nChanged " + filepath.Join(root, "internal", "a.go") + " and `docs/b.md`.\n"
	if err := os.WriteFile(filepath.Join(day, written.Format("1504")+"-abcd1234-x.md"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(t.TempDir(), "plain") // a project with no handoff folder
	sub := filepath.Join(root, "sub")            // a conversation started below the root

	dir := t.TempDir()
	start := now.Add(-time.Hour)
	in := func(cwd string) string {
		return fmt.Sprintf(`{"type":"user","uuid":"u-%s","timestamp":%q,"cwd":%q,"origin":{"kind":"human"},"message":{"content":"x"}}`, cwd, ts(start), cwd)
	}
	writeSession(t, dir, "a.jsonl", in(sub), fileLine(start.Add(time.Minute), sub, "Read", filepath.Join(root, "internal", "a.go")),
		fileLine(start.Add(2*time.Minute), sub, "Read", filepath.Join(root, "docs", "b.md")))
	// Before the window, but after the handoff: its edit makes one pointer stale.
	writeSession(t, dir, "b.jsonl", fileLine(now.Add(-150*time.Minute), root, "Edit", filepath.Join(root, "docs", "b.md")))
	writeSession(t, dir, "c.jsonl", in(plain), fileLine(start.Add(time.Minute), plain, "Read", filepath.Join(plain, "a.go")))

	var out bytes.Buffer
	if err := runContextReport(context.Background(), []string{"-config", configWith(t, ""), "-since", "2h", "-transcripts", dir}, &out); err != nil {
		t.Fatal(err)
	}
	section := out.String()[strings.Index(out.String(), "Memory across threads"):]
	for _, want := range []string{
		"1 conversation you typed in started in this period in a project with a handoff folder, 1 in one with none, left out",
		"1 (100%) would have received a pointer",
		"for those: p50 2 pointers from p50 1 handoff; 50% of the 2 pointers stale",
		"they name 2 files; the 2 named most make 100% of the pointers: docs/b.md 1, internal/a.go 1",
		root + "   1 conversation  1 with a pointer (100%)  p50 2 pointers  50% stale",
		plain + "  1 conversation  no handoff folder",
	} {
		if !strings.Contains(section, want) {
			t.Errorf("missing %q in:\n%s", want, section)
		}
	}
}
