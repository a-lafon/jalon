package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/a-lafon/jalon/internal/cli"
	"github.com/a-lafon/jalon/internal/ctxreport"
	"github.com/a-lafon/jalon/internal/handoff"
	"github.com/a-lafon/jalon/internal/transcript"
)

// replayFolders finds the project root of each conversation, as the hook does
// from its working directory, "" when it has none, and reads the handoff
// folder of each root. Nothing else is read. A folder that cannot be listed
// counts as none and a handoff that cannot be read is left out: this section
// is no reason to fail the report.
func replayFolders(convs []transcript.Conversation) ([]string, map[string]ctxreport.Folder) {
	roots := make([]string, len(convs))
	folders := map[string]ctxreport.Folder{}
	for i, c := range convs {
		if c.Cwd == "" {
			continue
		}
		root := projectRoot(c.Cwd)
		roots[i] = root
		if _, ok := folders[root]; ok {
			continue
		}
		folder := filepath.Join(root, ".jalon", "handoffs")
		names, err := listHandoffs(folder)
		if st, statErr := os.Stat(folder); statErr != nil || !st.IsDir() || err != nil {
			folders[root] = ctxreport.Folder{}
			continue
		}
		f := ctxreport.Folder{Exists: true}
		for _, n := range names {
			path := filepath.Join(folder, n)
			text, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			f.Handoffs = append(f.Handoffs, ctxreport.HandoffFile{Name: n, Follows: relHandoff(folder, followsOf(path)),
				Session: handoff.SessionOf(path), Text: string(text)})
		}
		folders[root] = f
	}
	return roots, folders
}

// maxPointed is the number of files the section names, those the most
// pointers name.
const maxPointed = 3

// printReplay prints, for the conversations that started in a period, what the
// handoffs of other threads of their project held about the files they touched.
func printReplay(out io.Writer, ps []ctxreport.ReplayProject) {
	fmt.Fprintln(out, "\nMemory across threads (transcripts, handoff folders)")
	if len(ps) == 0 {
		fmt.Fprintln(out, "  none in this period")
		return
	}
	var all ctxreport.ReplayProject
	// named sums the pointers by file path, whatever the project, and files
	// counts the files they name, a path once per project.
	noFolder, files, named := 0, 0, map[string]int{}
	for _, p := range ps {
		if !p.Folder {
			noFolder += p.Conversations
			continue
		}
		all.Conversations += p.Conversations
		all.Pointers = append(all.Pointers, p.Pointers...)
		all.Handoffs = append(all.Handoffs, p.Handoffs...)
		all.Stale += p.Stale
		files += len(p.Files)
		for f, n := range p.Files {
			named[f] += n
		}
	}
	fmt.Fprintf(out, "  %s you typed in started in this period in a project with a handoff folder, %d in one with none, left out\n",
		cli.Plural(all.Conversations, "conversation"), noFolder)
	if all.Conversations > 0 {
		fmt.Fprintf(out, "  %d (%s) would have received a pointer: a handoff of another thread of their project, written before they started, that cites a file they read or changed\n",
			len(all.Pointers), cli.PercentOf(float64(len(all.Pointers))/float64(all.Conversations)))
	}
	if len(all.Pointers) > 0 {
		n := sum(all.Pointers)
		fmt.Fprintf(out, "  for those: p50 %s from p50 %s; %s of the %s stale, their file changed since the handoff\n",
			cli.Plural(int(median(all.Pointers)), "pointer"), cli.Plural(int(median(all.Handoffs)), "handoff"),
			cli.PercentOf(float64(all.Stale)/float64(n)), cli.Plural(n, "pointer"))
		paths := make([]string, 0, len(named))
		for f := range named {
			paths = append(paths, f)
		}
		sort.Slice(paths, func(i, j int) bool {
			if named[paths[i]] != named[paths[j]] {
				return named[paths[i]] > named[paths[j]]
			}
			return paths[i] < paths[j]
		})
		top, most := 0, make([]string, 0, maxPointed)
		for _, f := range paths[:min(len(paths), maxPointed)] {
			top += named[f]
			most = append(most, fmt.Sprintf("%s %d", f, named[f]))
		}
		fmt.Fprintf(out, "  they name %s; the %d named most make %s of the pointers: %s\n",
			cli.Plural(files, "file"), len(most), cli.PercentOf(float64(top)/float64(n)), strings.Join(most, ", "))
	}
	sort.SliceStable(ps, func(i, j int) bool { return ps[i].Conversations > ps[j].Conversations })
	home, _ := os.UserHomeDir()
	fmt.Fprintln(out, "  by project, most conversations first:")
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, p := range ps[:min(len(ps), maxProjects)] {
		if !p.Folder {
			fmt.Fprintf(w, "    %s\t%s\tno handoff folder\n", homeTilde(p.Root, home), cli.Plural(p.Conversations, "conversation"))
			continue
		}
		line := fmt.Sprintf("%d with a pointer (%s)", len(p.Pointers), cli.PercentOf(float64(len(p.Pointers))/float64(p.Conversations)))
		if n := sum(p.Pointers); n > 0 {
			line += fmt.Sprintf("\tp50 %s\t%s stale", cli.Plural(int(median(p.Pointers)), "pointer"), cli.PercentOf(float64(p.Stale)/float64(n)))
		}
		fmt.Fprintf(w, "    %s\t%s\t%s\n", homeTilde(p.Root, home), cli.Plural(p.Conversations, "conversation"), line)
	}
	w.Flush()
	if more := len(ps) - maxProjects; more > 0 {
		fmt.Fprintf(out, "    %s not shown\n", cli.Plural(more, "more project"))
	}
	fmt.Fprintln(out, "  a pointer is one handoff and one file; the files are those Read, Edit, MultiEdit, Write and NotebookEdit named in the main conversation, by their path from the project root: a file reached through Bash or a subagent is not seen")
	fmt.Fprintln(out, "  stale is read from the changes those tools made in the transcripts read: a change made outside Claude Code, such as a pull or a manual edit, is not seen; it counts the pointers a session could have had, not whether they would have helped")
}

func sum(ns []int) int {
	t := 0
	for _, n := range ns {
		t += n
	}
	return t
}

// median is the p50 of ns, 0 when there is none.
func median(ns []int) float64 {
	fs := make([]float64, len(ns))
	for i, n := range ns {
		fs[i] = float64(n)
	}
	return ctxreport.Distribution(fs).P50
}
