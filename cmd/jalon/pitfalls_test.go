package main

import (
	"slices"
	"strings"
	"testing"
)

func TestPitfallItemsUnderEnglishAndFrenchHeadings(t *testing.T) {
	for _, tc := range []struct {
		text string
		want []string
	}{
		{"# Task\n\n## Pitfalls (checked on main)\n\n- First one.\n  still the first.\n- Second one.\n\n## Next steps\n\n- Not a pitfall.\n",
			[]string{"First one. still the first.", "Second one."}},
		{"## Pièges et ce qu'il ne faut pas refaire\n\n1. Premier piège.\n   - détail du premier.\n2. Second piège.\n\n```\n# a comment, not a heading\n```\n\n# Fin\n- Hors section.\n",
			[]string{"Premier piège. - détail du premier.", "Second piège. ``` # a comment, not a heading ```"}},
		{"## State\n\n- Not a pitfall.\n", nil},
	} {
		if got := pitfallItems(tc.text); !slices.Equal(got, tc.want) {
			t.Errorf("pitfallItems(%q) = %q, want %q", tc.text, got, tc.want)
		}
	}
}

// pitfallThread is a thread of four handoffs: one pitfall reworded a little in
// three of them, others in two only, two of which share words, and a handoff
// with no pitfalls section.
var pitfallThread = map[string]string{
	"2026-10-09/0900-aaaaaaaa-one.md": "# One\n\n## Pitfalls\n\n" +
		"- The fake server binds port 8080 twice; stop it by its PID, never by name.\n" +
		"- Never run the integration tests against the production database.\n" +
		"- The cache file is rebuilt on every start.\n",
	"2026-10-10/0900-aaaaaaaa-two.md": "Follows: 2026-10-09/0900-aaaaaaaa-one.md\n\n# Two\n\n## Pièges et ce qu'il ne faut pas refaire\n\n" +
		"- **Fake server**: binds port 8080 twice, stop it by its PID, never by name (checked on main).\n" +
		"- Never run the linter against the generated files.\n" +
		"- The cache file is rebuilt on every start.\n",
	"2026-10-11/0900-aaaaaaaa-three.md": "Follows: 2026-10-10/0900-aaaaaaaa-two.md\n\n# Three\n\n## Next steps\n\n- Ship it.\n",
	"2026-10-12/0900-aaaaaaaa-four.md": "Follows: 2026-10-11/0900-aaaaaaaa-three.md\n\n# Four\n\n## Pitfalls (checked on main)\n\n" +
		"- The fake server binds port 8080 twice: stop it by PID, never by its name.\n" +
		"- Never run the integration tests against the production database.\n" +
		"- Never run the linter against the generated files.\n",
}

const pitfallList = "\nPitfalls repeated in 3 handoffs of this thread or more, candidates for CLAUDE.md or the memory, for the user to decide:\n" +
	"- in 3 handoffs: The fake server binds port 8080 twice: stop it by PID, never by its name.\n"

func TestHandoffsThreadListsRepeatedPitfalls(t *testing.T) {
	handoffProject(t, pitfallThread)
	out := handoffsOut(t, "-thread")
	if !strings.HasSuffix(out, "\n# Four\n\n## Pitfalls (checked on main)\n\n"+
		"- The fake server binds port 8080 twice: stop it by PID, never by its name.\n"+
		"- Never run the integration tests against the production database.\n"+
		"- Never run the linter against the generated files.\n"+pitfallList) {
		t.Errorf("want the list after the last handoff, got:\n%s", out)
	}
}

func TestHandoffsThreadWithoutRepeatedPitfall(t *testing.T) {
	handoffProject(t, pitfallThread)
	// The thread up to the second handoff: each pitfall is in two handoffs at most.
	if out := handoffsOut(t, "-thread", "two"); strings.Contains(out, "Pitfalls repeated") {
		t.Errorf("listed a pitfall of two handoffs:\n%s", out)
	}
	if out := handoffsOut(t, "-thread", "one"); !strings.Contains(out, "it starts the thread") || strings.Contains(out, "Pitfalls repeated") {
		t.Errorf("thread of one handoff:\n%s", out)
	}
}

// The list reads the handoffs -thread leaves out over its bound too.
func TestHandoffsThreadCountsPitfallsOfSkippedHandoffs(t *testing.T) {
	files := map[string]string{}
	pad := strings.Repeat("x", threadPrintLimit/7)
	prev := ""
	for i := range 8 {
		name := "2026-10-10/0" + string(rune('1'+i)) + "00-aaaaaaaa-step.md"
		text := "# step " + string(rune('1'+i)) + "\n" + pad + "\n"
		if i == 1 || i == 2 || i == 7 {
			text += "## Pitfalls\n\n- The build cache must be cleared after a rename.\n"
		}
		if prev != "" {
			text = "Follows: " + prev + "\n" + text
		}
		files[name], prev = text, name
	}
	handoffProject(t, files)
	out := handoffsOut(t, "-thread")
	if !strings.Contains(out, "Not printed, as the thread is over 100 KB:") ||
		!strings.HasSuffix(out, "- in 3 handoffs: The build cache must be cleared after a rename.\n") {
		t.Errorf("got:\n%s", out[strings.LastIndex(out, "# step"):])
	}
}

// A pitfall the latest handoff dropped is no candidate: it was withdrawn.
func TestRepeatedPitfallsLeavesOutWhatTheLatestHandoffDropped(t *testing.T) {
	kept, dropped := "The build cache must be cleared after a rename.", "A signal cannot reach a background server here."
	got := repeatedPitfalls([][]string{{kept, dropped}, {dropped, kept}, {kept, dropped}, {kept}})
	if len(got) != 1 || got[0].text != kept || got[0].count != 4 {
		t.Errorf("repeated = %+v, want the kept pitfall alone, in 4 handoffs", got)
	}
	if got := repeatedPitfalls(nil); got != nil {
		t.Errorf("no handoff gave %+v", got)
	}
}
