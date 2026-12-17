package main

import (
	"bufio"
	"cmp"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/a-lafon/jalon/internal/ctxreport"
	"github.com/a-lafon/jalon/internal/handoff"
)

// threadPrintLimit is the size of a thread above which jalon handoffs -thread
// prints only its first handoff and its last threadTail ones: a bound above the
// longest thread measured, 14 handoffs and 86 KB, not a measured limit.
const (
	threadPrintLimit = 100 << 10
	threadTail       = 5
)

// runHandoffs prints a handoff of the project in the working directory, picked
// from args, or with -thread the thread it ends, with their text, so the
// /jalon-resume and /jalon-recap commands leave the listing to the binary. With
// -about it lists, without their text, the handoffs of every thread that cite
// the path args give or hold their words.
func runHandoffs(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("handoffs", flag.ContinueOnError)
	thread := flags.Bool("thread", false, "print the whole thread the handoff ends, back to its first handoff")
	about := flags.Bool("about", false, "list the handoffs of every thread that cite a path, or whose name or title holds words")
	if err := flags.Parse(args); err != nil {
		return err
	}
	wd, err := os.Getwd()
	if err != nil {
		return err
	}
	folder := handoffFolder(wd)
	names, err := listHandoffs(folder)
	if err != nil {
		return err
	}
	if len(names) == 0 {
		fmt.Fprintf(out, "No handoff in %s.\n", folder)
		return nil
	}
	if *about {
		return printAbout(out, folder, names, flags.Args())
	}
	// A path to a handoff of another checkout resolves to nothing here, and the
	// word match below would fall through to this project's latest one: the
	// wrong handoff, printed in full under a warning, resumes the wrong work.
	// shortcut: absolute paths only, the pasted-path case; widen it the day a
	// relative path out of the project shows up.
	if a := flags.Args(); len(a) == 1 && filepath.IsAbs(a[0]) && !slices.Contains(names, relName(folder, a[0])) {
		if st, err := os.Stat(a[0]); err == nil && !st.IsDir() {
			return fmt.Errorf("%s is not a handoff of %s", a[0], folder)
		}
	}
	picked, matched := pickHandoff(folder, names, wd, flags.Args())
	if !matched {
		fmt.Fprintf(out, "No handoff matched %q: the latest one is used.\n", strings.Join(flags.Args(), " "))
	}
	if *thread {
		return printThread(out, folder, names, picked)
	}
	i := slices.Index(names, picked)
	before := "none"
	if i > 0 {
		prev := names[max(0, i-2):i]
		slices.Reverse(prev)
		before = strings.Join(prev, ", ")
	}
	parent, left := followedHandoff(folder, names, picked)
	// transcript.pickedHandoff reads these two first lines back from the transcript.
	fmt.Fprintf(out, "Folder: %s\nHandoff: %s\nBefore it: %s\n", folder, picked, before)
	if left != "" {
		fmt.Fprintln(out, left)
	}
	// Named, not printed: the resume names them and opens one only when asked.
	for _, r := range relatedOf(filepath.Join(folder, picked)) {
		if r = relHandoff(folder, r); slices.Contains(names, r) {
			fmt.Fprintf(out, "Related: %s, %q\n", r, firstHeading(filepath.Join(folder, r)))
		} else {
			fmt.Fprintf(out, "Related: %s, which %s names and which is not in the folder.\n", r, picked)
		}
	}
	if err := printHandoff(out, folder, picked, ""); err != nil {
		return err
	}
	if parent == "" {
		return nil
	}
	return printHandoff(out, folder, parent, ", the handoff it follows")
}

// followedHandoff is the handoff picked follows, to print with it so a resume
// reads the generation before it without opening the file, and left is the line
// saying why there is none to print: it is not in the folder, or the two are
// over threadPrintLimit.
func followedHandoff(folder string, names []string, picked string) (parent, left string) {
	parent = relHandoff(folder, followsOf(filepath.Join(folder, picked)))
	switch {
	case parent == "":
		return "", ""
	case !slices.Contains(names, parent):
		return "", fmt.Sprintf("Goes on in %s, which %s names and which is not in the folder.", parent, picked)
	case handoffSize(folder, picked)+handoffSize(folder, parent) > threadPrintLimit:
		return "", fmt.Sprintf("Not printed, as the thread is over %s: %s.", kb(threadPrintLimit), parent)
	}
	return parent, ""
}

// handoffSize is the size of the handoff, 0 when it cannot be read.
func handoffSize(folder, name string) int64 {
	fi, err := os.Stat(filepath.Join(folder, name))
	if err != nil {
		return 0
	}
	return fi.Size()
}

// relHandoff is the handoff a Follows: line names, by its path relative to the
// folder.
func relHandoff(folder, follows string) string {
	if filepath.IsAbs(follows) {
		if rel, err := filepath.Rel(folder, follows); err == nil {
			return filepath.ToSlash(rel)
		}
	}
	return follows
}

// listHandoffs is the .md files under folder, at any depth, by their path
// relative to it with / separators, in path order: the last is the latest. A
// missing folder holds none.
func listHandoffs(folder string) ([]string, error) {
	var names []string
	err := filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == folder && os.IsNotExist(err) {
				return fs.SkipAll
			}
			return err
		}
		if d.Type().IsRegular() && strings.HasSuffix(d.Name(), ".md") {
			rel, err := filepath.Rel(folder, path)
			if err != nil {
				return err
			}
			names = append(names, filepath.ToSlash(rel))
		}
		return nil
	})
	slices.Sort(names)
	return names, err
}

// relName is the name p would have under folder, "" when it has none.
func relName(folder, p string) string {
	rel, err := filepath.Rel(folder, p)
	if err != nil {
		return ""
	}
	return filepath.ToSlash(rel)
}

// pickHandoff picks a handoff from names: the one args name by its path,
// absolute or relative to wd or to folder; else the latest whose name or first
// heading holds args' words, ignoring case; else the latest, and matched is
// false when args were given.
func pickHandoff(folder string, names []string, wd string, args []string) (picked string, matched bool) {
	latest := names[len(names)-1]
	if len(args) == 0 {
		return latest, true
	}
	if len(args) == 1 {
		for _, p := range []string{args[0], filepath.Join(wd, args[0]), filepath.Join(folder, args[0])} {
			if !filepath.IsAbs(p) {
				continue
			}
			if rel := relName(folder, p); slices.Contains(names, rel) {
				return rel, true
			}
		}
	}
	words := strings.ToLower(strings.Join(args, " "))
	for i := len(names) - 1; i >= 0; i-- {
		if strings.Contains(strings.ToLower(names[i]), words) ||
			strings.Contains(strings.ToLower(firstHeading(filepath.Join(folder, names[i]))), words) {
			return names[i], true
		}
	}
	return latest, false
}

// headLines is how many lines of a handoff are searched for its first heading
// and its Follows: line.
const headLines = 10

// firstHeading is the first Markdown heading in the handoff's first lines, ""
// when there is none.
func firstHeading(path string) string {
	h, _ := headLine(path, func(line string) (string, bool) {
		if strings.HasPrefix(line, "#") {
			return strings.TrimSpace(strings.TrimLeft(line, "#")), true
		}
		return "", false
	})
	return h
}

// followsOf is the handoff the handoff at path continues, from its Follows:
// line, "" when it has none.
func followsOf(path string) string {
	f, _ := headLine(path, func(line string) (string, bool) {
		v, ok := strings.CutPrefix(line, "Follows:")
		return strings.TrimSpace(v), ok
	})
	return f
}

// relatedOf is what the Related: lines among the handoff's first headLines
// lines name: handoffs of other threads its session's model chose to relate.
func relatedOf(path string) []string {
	var out []string
	headLine(path, func(line string) (string, bool) {
		if v, ok := strings.CutPrefix(line, "Related:"); ok && strings.TrimSpace(v) != "" {
			out = append(out, strings.TrimSpace(v))
		}
		return "", false
	})
	return out
}

// headLine is the value match finds in the first of the file's first headLines
// lines it accepts.
func headLine(path string, match func(string) (string, bool)) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for i := 0; i < headLines && sc.Scan(); i++ {
		if v, ok := match(strings.TrimSpace(sc.Text())); ok {
			return v, true
		}
	}
	return "", false
}

// printThread prints the thread that ends with last, first handoff first, and
// the text of all its handoffs, or of the first and the last threadTail ones
// when they total more than threadPrintLimit.
func printThread(out io.Writer, folder string, names []string, last string) error {
	chain := []string{last}
	missing, namedBy := "", ""
	for cur := last; ; {
		next := relHandoff(folder, followsOf(filepath.Join(folder, cur)))
		if next == "" {
			break
		}
		if !slices.Contains(names, next) {
			missing, namedBy = next, cur
			break
		}
		if slices.Contains(chain, next) {
			break // a loop of Follows: lines: the thread ends where it comes back
		}
		chain = append(chain, next)
		cur = next
	}
	slices.Reverse(chain)

	var total int64
	for _, n := range chain {
		fi, err := os.Stat(filepath.Join(folder, n))
		if err != nil {
			return err
		}
		total += fi.Size()
	}
	if len(chain) == 1 {
		fmt.Fprintf(out, "Folder: %s\nThread: 1 handoff, %s, %s: it starts the thread.\n", folder, kb(total), last)
	} else {
		fmt.Fprintf(out, "Folder: %s\nThread: %d handoffs, %s, from %s to %s.\n", folder, len(chain), kb(total), chain[0], last)
	}
	if missing != "" {
		fmt.Fprintf(out, "Goes on in %s, which %s names and which is not in the folder.\n", missing, namedBy)
	}
	printed := chain
	if total > threadPrintLimit && len(chain) > 1+threadTail {
		skipped := chain[1 : len(chain)-threadTail]
		fmt.Fprintf(out, "Not printed, as the thread is over %s: %s.\n", kb(threadPrintLimit), strings.Join(skipped, ", "))
		printed = append([]string{chain[0]}, chain[len(chain)-threadTail:]...)
	}
	for _, n := range printed {
		if err := printHandoff(out, folder, n, ""); err != nil {
			return err
		}
	}
	return nil
}

// printHandoff prints the handoff's name, what note says it is, and its text.
func printHandoff(out io.Writer, folder, name, note string) error {
	b, err := os.ReadFile(filepath.Join(folder, name))
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "\n=== %s%s\n%s", name, note, b)
	if len(b) > 0 && b[len(b)-1] != '\n' {
		fmt.Fprintln(out)
	}
	return nil
}

// printAbout prints, most recent first, the name, thread and title of the
// handoffs of every thread that cite the path args give, matched from the
// project root as the context report matches them, a relative path read from
// the root, or whose name or title
// holds args' words as pickHandoff matches them. For a handoff that cites the
// path it says whether the file was modified since the handoff was last
// written, or is gone.
func printAbout(out io.Writer, folder string, names []string, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("-about needs a path or words")
	}
	root := filepath.Dir(filepath.Dir(folder))
	words := strings.Join(args, " ")
	// A relative path is read from the root, as handoffs cite them, not from the
	// working directory.
	target := ctxreport.RelTo(root, words)
	file := target
	if !filepath.IsAbs(file) {
		file = filepath.Join(root, file)
	}
	fi, statErr := os.Stat(file)
	fmt.Fprintf(out, "Folder: %s\nAbout: %s, as a path from the root %s\n", folder, target, root)
	found, cited := 0, false
	lower := strings.ToLower(words)
	for i := len(names) - 1; i >= 0; i-- {
		path := filepath.Join(folder, names[i])
		title := firstHeading(path)
		cites := citedFiles(root, path)[target]
		if !cites && !strings.Contains(strings.ToLower(names[i]), lower) && !strings.Contains(strings.ToLower(title), lower) {
			continue
		}
		found++
		thread := cmp.Or(threadOf(names[i]), "none")
		note := ""
		if cites {
			cited = true
			// shortcut: modification time, not git history; upgrade if it over-reports in use
			note = ", " + modifiedSince(fi, statErr, path)
		}
		fmt.Fprintf(out, "%s, thread %s: %q%s\n", names[i], thread, title, note)
	}
	if found == 0 {
		fmt.Fprintf(out, "No handoff cites %s or holds %q in its name or title.\n", target, words)
	}
	if cited {
		fmt.Fprintln(out, "Modified since: the file's modification time is later than the handoff's. A checkout or a rebase sets it too, so a file said modified may hold the same content.")
	}
	return nil
}

// modifiedSince says whether the file fi describes was modified after the
// handoff at path was last written, or is gone when statErr is set.
func modifiedSince(fi os.FileInfo, statErr error, path string) string {
	if statErr != nil {
		return "file gone"
	}
	h, err := os.Stat(path)
	switch {
	case err != nil:
		return "not known"
	case fi.ModTime().After(h.ModTime()):
		return "modified since"
	}
	return "not modified since"
}

// citedFiles are the files the handoff at path cites, by their path from root
// as the context report matches them: an absolute and a relative form of one
// path meet, and one name in two directories is two files.
func citedFiles(root, path string) map[string]bool {
	files := map[string]bool{}
	b, err := os.ReadFile(path)
	if err != nil {
		return files
	}
	for _, p := range handoff.Paths(string(b)) {
		files[ctxreport.RelTo(root, p)] = true
	}
	return files
}

// maxRelated is how many handoffs of other threads an advice offers at most.
const maxRelated = 3

// candidate is a handoff of another thread that an advice offers to relate.
type candidate struct {
	name, title string
	score       float64
}

// relatedCandidates are at most maxRelated handoffs of other threads of the
// project at root that cite files the session worked on, by their paths files,
// the highest score first. A file counts for one over the number of threads
// whose handoffs cite it, so a file every session reads weighs little; a
// handoff's score is the sum over the files it shares with the session, and a
// thread gives only its best handoff, the latest on a tie. The session's own
// thread is never one: thread, the threads of parent and the handoffs it
// follows, and those of the handoffs whose Session: line names session.
func relatedCandidates(root string, files []string, thread, parent, session string) []candidate {
	worked := map[string]bool{}
	for _, f := range files {
		if !handoff.IsPath(f) { // a handoff is the memory itself, not a file it points to
			worked[ctxreport.RelTo(root, f)] = true
		}
	}
	if len(worked) == 0 {
		return nil
	}
	folder := filepath.Join(root, ".jalon", "handoffs")
	names, err := listHandoffs(folder)
	if err != nil {
		return nil
	}
	type cites struct {
		name, thread string
		files        []string
	}
	var hs []cites
	citing := map[string]map[string]bool{} // the threads that cite each file
	follows := map[string]string{}
	var sessions []string
	for _, n := range names {
		b, err := os.ReadFile(filepath.Join(folder, n))
		if err != nil {
			continue
		}
		text := string(b)
		h := cites{name: n, thread: cmp.Or(threadOf(n), n)}
		for _, p := range handoff.Paths(text) {
			f := ctxreport.RelTo(root, p)
			if citing[f] == nil {
				citing[f] = map[string]bool{}
			}
			citing[f][h.thread] = true
			h.files = append(h.files, f)
		}
		hs = append(hs, h)
		follows[n] = relHandoff(folder, headOf(text, "Follows:"))
		if session != "" && headOf(text, "Session:") == session {
			sessions = append(sessions, n)
		}
	}
	own := map[string]bool{thread: true}
	seen := map[string]bool{}
	for _, n := range append(sessions, parent) {
		for ; n != "" && !seen[n]; n = follows[n] {
			seen[n], own[cmp.Or(threadOf(n), n)] = true, true
		}
	}
	best := map[string]candidate{}
	for _, h := range hs {
		if own[h.thread] {
			continue
		}
		slices.Sort(h.files)
		score := 0.0
		for i, f := range h.files {
			if worked[f] && (i == 0 || h.files[i-1] != f) {
				score += 1 / float64(len(citing[f]))
			}
		}
		if score > 0 && score >= best[h.thread].score {
			best[h.thread] = candidate{name: h.name, score: score}
		}
	}
	var out []candidate
	for _, c := range best {
		out = append(out, c)
	}
	slices.SortFunc(out, func(a, b candidate) int {
		return cmp.Or(cmp.Compare(b.score, a.score), strings.Compare(b.name, a.name))
	})
	out = out[:min(len(out), maxRelated)]
	for i := range out {
		out[i].title = firstHeading(filepath.Join(folder, out[i].name))
	}
	return out
}

// headOf is the value after prefix on the first of text's first headLines
// lines that starts with it, "" when none does.
func headOf(text, prefix string) string {
	for i, line := range strings.SplitN(text, "\n", headLines+1) {
		if i == headLines {
			break
		}
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), prefix); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// kb is size in kilobytes, rounded up, as "86 KB".
func kb(size int64) string { return fmt.Sprintf("%d KB", (size+1023)/1024) }
