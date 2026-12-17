package ctxreport

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/a-lafon/jalon/internal/handoff"
	"github.com/a-lafon/jalon/internal/transcript"
)

// HandoffFile is a handoff of a project's handoff folder, as the replay reads it.
type HandoffFile struct {
	// Name is its path relative to the handoff folder, with / separators, and
	// Follows the name its Follows: line gives, "" when it has none.
	Name, Follows string
	// Session is the session ID its Session: line names.
	Session string
	// Text is what it says, read for the paths it cites.
	Text string
}

// Folder is the handoff folder of a project, by its root: Exists is false when
// the project has none.
type Folder struct {
	Exists   bool
	Handoffs []HandoffFile
}

// ReplayProject is what the handoffs of other threads of a project held for
// its conversations that started in a period.
type ReplayProject struct {
	Root   string
	Folder bool
	// Conversations started in the period; Pointers and Handoffs give, for each
	// one that would have received a pointer, the pointers and the handoffs they
	// come from. A pointer is a handoff of another thread, written before the
	// conversation started, that cites a file the conversation read or changed:
	// one per handoff and file.
	Conversations      int
	Pointers, Handoffs []int
	// Stale is the pointers whose file a transcript of the project changed
	// between the handoff's time and the conversation's start.
	Stale int
	// Files counts the pointers by the file they name, by its path from the
	// root: a file many handoffs cite and many conversations read, such as a
	// README, makes many pointers by itself.
	Files map[string]int
}

// handoffName is a handoff name with its time and thread: a day folder or a
// flat name with the date, then time, thread ID and slug.
var handoffName = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})[-/](\d{4})-([0-9a-z]{8})-.+\.md$`)

// cited is a handoff of a folder with its time, thread and cited paths.
type cited struct {
	HandoffFile
	time   time.Time
	thread string
	files  map[string]bool
}

// ReplayBetween replays, for each conversation a person typed in that started
// in [from, to), the handoffs of other threads of its project: roots[i] is the
// project root of convs[i], "" when it has none, and folders the handoff folder
// of each root. A conversation's own thread is the handoff it resumed from, its
// ancestors by Follows:, the handoffs it wrote or that name it on their
// Session: line, and every handoff of their thread IDs. The files it touched
// are those its file tools named; whether one changed since a handoff is read
// from the Edit, MultiEdit, Write and NotebookEdit calls of the project's
// transcripts alone.
func ReplayBetween(convs []transcript.Conversation, roots []string, folders map[string]Folder, from, to time.Time) []ReplayProject {
	handoffs := map[string][]cited{}
	for root, f := range folders {
		for _, h := range f.Handoffs {
			m := handoffName.FindStringSubmatch(h.Name)
			if m == nil {
				continue // no time nor thread to place it by
			}
			at, err := time.ParseInLocation("2006-01-02 1504", m[1]+" "+m[2], time.Local)
			if err != nil {
				continue
			}
			c := cited{HandoffFile: h, time: at, thread: m[3], files: map[string]bool{}}
			for _, p := range handoff.Paths(h.Text) {
				c.files[relTo(root, p)] = true
			}
			handoffs[root] = append(handoffs[root], c)
		}
	}

	// edits are the times each file of a root was changed at, by its path
	// relative to the root.
	edits := map[string]map[string][]time.Time{}
	for ci, c := range convs {
		for _, u := range c.Files {
			if root := roots[ci]; u.Edit && root != "" {
				if edits[root] == nil {
					edits[root] = map[string][]time.Time{}
				}
				f := relTo(root, u.Path)
				edits[root][f] = append(edits[root][f], u.Time)
			}
		}
	}

	byRoot := map[string]*ReplayProject{}
	var out []*ReplayProject
	for ci, c := range convs {
		root := roots[ci]
		if c.Human == 0 || len(c.Requests) == 0 || root == "" {
			continue
		}
		start := c.Requests[0].Time
		if start.Before(from) || !start.Before(to) {
			continue
		}
		p := byRoot[root]
		if p == nil {
			p = &ReplayProject{Root: root, Folder: folders[root].Exists}
			byRoot[root] = p
			out = append(out, p)
		}
		p.Conversations++
		touched := map[string]bool{}
		for _, u := range c.Files {
			if !handoff.IsPath(u.Path) { // a handoff is the memory itself, not a file it points to
				touched[relTo(root, u.Path)] = true
			}
		}
		own := ownThreads(c, root, handoffs[root])
		pointers, sources, stale := 0, 0, 0
		for _, h := range handoffs[root] {
			if !h.time.Before(start) || own[h.thread] || own[h.Name] {
				continue
			}
			n := 0
			for f := range h.files {
				if !touched[f] {
					continue
				}
				n++
				if p.Files == nil {
					p.Files = map[string]int{}
				}
				p.Files[f]++
				if slices.ContainsFunc(edits[root][f], func(t time.Time) bool { return t.After(h.time) && t.Before(start) }) {
					stale++
				}
			}
			if n > 0 {
				pointers, sources = pointers+n, sources+1
			}
		}
		if pointers > 0 {
			p.Pointers = append(p.Pointers, pointers)
			p.Handoffs = append(p.Handoffs, sources)
			p.Stale += stale
		}
	}
	res := make([]ReplayProject, len(out))
	for i, p := range out {
		res[i] = *p
	}
	return res
}

// ownThreads are the names and thread IDs of the handoffs of c's own thread.
func ownThreads(c transcript.Conversation, root string, hs []cited) map[string]bool {
	follows := map[string]string{}
	for _, h := range hs {
		follows[h.Name] = h.Follows
	}
	own := map[string]bool{}
	folder := filepath.Join(root, ".jalon", "handoffs")
	mark := func(name string) {
		for name != "" && !own[name] {
			own[name] = true
			if m := handoffName.FindStringSubmatch(name); m != nil {
				own[m[3]] = true
			}
			name = follows[name]
		}
	}
	if c.Resume != nil {
		mark(relTo(folder, c.Resume.Path))
	}
	for _, w := range c.Writes {
		mark(relTo(folder, w.Path))
	}
	for _, h := range hs {
		if h.Session != "" && (h.Session == c.SessionID || slices.Contains(c.Sessions, h.Session)) {
			mark(h.Name)
		}
	}
	return own
}

// relTo is p relative to root, with / separators, when p is under root;
// otherwise p cleaned. A path cited as absolute and one cited as relative to
// the root thus meet.
func relTo(root, p string) string {
	p = filepath.Clean(p)
	if filepath.IsAbs(p) {
		r, err := filepath.Rel(root, p)
		if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			return p
		}
		p = r
	}
	return filepath.ToSlash(p)
}
