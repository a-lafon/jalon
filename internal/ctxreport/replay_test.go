package ctxreport

import (
	"slices"
	"testing"
	"time"

	"github.com/a-lafon/jalon/internal/transcript"
)

func TestReplayBetween(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 10, 12, h, m, 0, 0, time.Local) }
	read := func(p string) transcript.FileUse { return transcript.FileUse{Path: p, Time: at(10, 1)} }
	edit := func(p string, h, m int) transcript.FileUse {
		return transcript.FileUse{Path: p, Time: at(h, m), Edit: true}
	}
	// conv started at 10:00 in /r, read two files and resumed from the
	// handoff of thread own00002, which follows one of thread anc00001.
	conv := transcript.Conversation{SessionID: "s1", Human: 1,
		Requests: []transcript.Request{{Time: at(10, 0)}},
		Files:    []transcript.FileUse{read("/r/internal/a.go"), read("/r/docs/default.md"), read("/r/.jalon/handoffs/2026-10-12/0900-own00002-y.md")},
		Resume:   &transcript.Resume{Path: "/r/.jalon/handoffs/2026-10-12/0900-own00002-y.md", Time: at(10, 0)},
		Writes:   []transcript.Write{{Path: "/r/.jalon/handoffs/2026-10-12/1030-own00003-z.md", Time: at(10, 30)}},
	}
	h := func(name, text string) HandoffFile { return HandoffFile{Name: name, Text: text} }
	tests := map[string]struct {
		handoffs []HandoffFile
		others   []transcript.FileUse // the file uses of another conversation of /r
		noFolder bool
		pointers []int
		stale    int
	}{
		"absolute and relative citations meet": {
			handoffs: []HandoffFile{h("2026-10-12/0800-oth00001-a.md", "Changed /r/internal/a.go."), h("2026-10-12/0810-oth00002-b.md", "See `internal/a.go`")},
			pointers: []int{2},
		},
		"same file name in another directory": {
			handoffs: []HandoffFile{h("2026-10-12/0800-oth00001-a.md", "prompts/default.md and default.md")},
		},
		"written after the conversation started": {
			handoffs: []HandoffFile{h("2026-10-12/1000-oth00001-a.md", "internal/a.go")},
		},
		"its own thread": {
			handoffs: []HandoffFile{
				{Name: "2026-10-12/0900-own00002-y.md", Follows: "2026-10-12/0800-anc00001-x.md", Text: "internal/a.go"},
				h("2026-10-12/0800-anc00001-x.md", "internal/a.go"),
				h("2026-10-12/0700-own00002-w.md", "internal/a.go"),                                    // same thread ID, off the Follows chain
				h("2026-10-12/0600-own00003-v.md", "internal/a.go"),                                    // the thread of a handoff it wrote
				{Name: "2026-10-12/0500-ses00001-u.md", Session: "s1", Text: "internal/a.go"},          // names it on its Session: line
				h("2026-10-12/0900-oth00001-a.md", "/r/.jalon/handoffs/2026-10-12/0900-own00002-y.md"), // cites a handoff it read
			},
		},
		"changed since the handoff": {
			handoffs: []HandoffFile{h("2026-10-12/0800-oth00001-a.md", "internal/a.go docs/default.md")},
			others:   []transcript.FileUse{edit("/r/internal/a.go", 8, 30), edit("/r/docs/default.md", 7, 30), read("/r/docs/default.md")},
			pointers: []int{2},
			stale:    1,
		},
		"no handoff folder": {noFolder: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			other := transcript.Conversation{SessionID: "s2", Files: tt.others}
			elsewhere := transcript.Conversation{SessionID: "s3", Files: []transcript.FileUse{edit("/q/internal/a.go", 8, 30)}}
			folders := map[string]Folder{"/r": {Exists: !tt.noFolder, Handoffs: tt.handoffs}}
			got := ReplayBetween([]transcript.Conversation{conv, other, elsewhere}, []string{"/r", "/r", "/q"}, folders, at(9, 0), at(11, 0))
			if len(got) != 1 || got[0].Root != "/r" || got[0].Conversations != 1 || got[0].Folder == tt.noFolder {
				t.Fatalf("projects = %+v, want /r with one conversation", got)
			}
			if !slices.Equal(got[0].Pointers, tt.pointers) || got[0].Stale != tt.stale {
				t.Errorf("pointers %v stale %d, want %v and %d", got[0].Pointers, got[0].Stale, tt.pointers, tt.stale)
			}
			byFile, total := 0, 0
			for _, n := range got[0].Files {
				byFile += n
			}
			for _, n := range tt.pointers {
				total += n
			}
			if byFile != total {
				t.Errorf("pointers by file %v sum to %d, want %d", got[0].Files, byFile, total)
			}
		})
	}
}

func TestReplayBetweenKeepsTheConversationsOfThePeriod(t *testing.T) {
	at := func(h int) time.Time { return time.Date(2026, 10, 12, h, 0, 0, 0, time.Local) }
	conv := func(h, human int) transcript.Conversation {
		return transcript.Conversation{Human: human, Requests: []transcript.Request{{Time: at(h)}}}
	}
	convs := []transcript.Conversation{conv(8, 1), conv(10, 1), conv(10, 0), conv(10, 1), conv(12, 1)}
	got := ReplayBetween(convs, []string{"/r", "/r", "/r", "", "/r"}, map[string]Folder{}, at(9), at(11))
	if len(got) != 1 || got[0].Conversations != 1 || got[0].Folder {
		t.Errorf("projects = %+v, want the one typed conversation with a root that started in the period", got)
	}
}
