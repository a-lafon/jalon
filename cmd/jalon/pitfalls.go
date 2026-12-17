package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// A pitfall is repeated when it is in pitfallRepeats handoffs of a thread or
// more: written once, then inherited at least twice.
const pitfallRepeats = 3

// samePitfall is the share of words two pitfalls must have in common, of all
// the words of either (Jaccard), to be taken as one pitfall reworded: on real
// threads, 0.5 missed twice as many real repeats and 0.3 merged different
// pitfalls.
const samePitfall = 0.4

// wordShare is the share of words a and b have in common, of all the words of
// either, 0 when both are empty.
func wordShare(a, b map[string]bool) float64 {
	common := 0
	for w := range a {
		if b[w] {
			common++
		}
	}
	if union := len(a) + len(b) - common; union > 0 {
		return float64(common) / float64(union)
	}
	return 0
}

// printRepeatedPitfalls prints the pitfalls of the last handoff of chain that
// are repeated across its handoffs, first to last, each once in its latest
// wording with the number of handoffs that carry it, and nothing when there is
// none. It reads every
// handoff of chain, the ones -thread leaves out too.
func printRepeatedPitfalls(out io.Writer, folder string, chain []string) error {
	items := make([][]string, len(chain))
	for i, n := range chain {
		b, err := os.ReadFile(filepath.Join(folder, n))
		if err != nil {
			return err
		}
		items[i] = pitfallItems(string(b))
	}
	repeated := repeatedPitfalls(items)
	if len(repeated) == 0 {
		return nil
	}
	fmt.Fprintf(out, "\nPitfalls repeated in %d handoffs of this thread or more, candidates for CLAUDE.md or the memory, for the user to decide:\n", pitfallRepeats)
	for _, r := range repeated {
		fmt.Fprintf(out, "- in %d handoffs: %s\n", r.count, r.text)
	}
	return nil
}

type repeatedPitfall struct {
	text  string
	count int
}

// repeatedPitfalls follows each pitfall of the latest handoff back: it takes,
// in every earlier handoff, the unclaimed pitfall most like it, then compares
// with that one's wording, so a pitfall reworded a little at each handoff is
// still followed. Claiming keeps two pitfalls of one handoff from being merged.
// A pitfall the latest handoff no longer carries is not listed, however long it
// was inherited: it was dropped as done, moot or wrong, as handoffs withdraw
// the pitfalls that stopped being true.
func repeatedPitfalls(handoffs [][]string) []repeatedPitfall {
	words := make([][]map[string]bool, len(handoffs))
	claimed := make([][]bool, len(handoffs))
	for i, items := range handoffs {
		claimed[i] = make([]bool, len(items))
		for _, it := range items {
			words[i] = append(words[i], pitfallWords(it))
		}
	}
	var repeated []repeatedPitfall
	if len(handoffs) == 0 {
		return nil
	}
	last := len(handoffs) - 1
	for j, text := range handoffs[last] {
		cur, count := words[last][j], 1
		for k := last - 1; k >= 0; k-- {
			best, bestShare := -1, samePitfall
			for l, w := range words[k] {
				if s := wordShare(cur, w); !claimed[k][l] && s >= bestShare {
					best, bestShare = l, s
				}
			}
			if best >= 0 {
				claimed[k][best] = true
				cur = words[k][best]
				count++
			}
		}
		if count >= pitfallRepeats {
			repeated = append(repeated, repeatedPitfall{text, count})
		}
	}
	return repeated
}

// pitfallItems is the top-level list items of the handoff's pitfalls section,
// the one whose heading starts with "Pitfalls" or "Pièges", each with its
// continuation and nested lines joined by spaces.
func pitfallItems(text string) []string {
	var items []string
	level := 0 // the section's heading level, 0 outside it
	fenced := false
	for line := range strings.SplitSeq(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fenced = !fenced
		}
		if h := strings.TrimLeft(line, "#"); !fenced && h != line && strings.HasPrefix(h, " ") {
			if lvl := len(line) - len(h); level == 0 || lvl <= level {
				level = 0
				title := strings.ToLower(strings.TrimSpace(h))
				if strings.HasPrefix(title, "pitfall") || strings.HasPrefix(title, "piège") {
					level = lvl
				}
				continue
			}
		}
		if level == 0 || strings.TrimSpace(line) == "" {
			continue
		}
		if rest, ok := listItem(line); ok {
			items = append(items, rest)
		} else if len(items) > 0 {
			items[len(items)-1] += " " + strings.TrimSpace(line)
		}
	}
	return items
}

// listItem is the text of a top-level list item line, "- ", "* " or "1. ".
func listItem(line string) (string, bool) {
	for _, p := range []string{"- ", "* "} {
		if rest, ok := strings.CutPrefix(line, p); ok {
			return strings.TrimSpace(rest), true
		}
	}
	digits := strings.TrimLeft(line, "0123456789")
	if len(digits) < len(line) {
		for _, p := range []string{". ", ") "} {
			if rest, ok := strings.CutPrefix(digits, p); ok {
				return strings.TrimSpace(rest), true
			}
		}
	}
	return "", false
}

// pitfallStopWords are common French and English words of three letters or
// more, which two different pitfalls share without saying the same thing.
var pitfallStopWords = map[string]bool{}

func init() {
	for _, w := range strings.Fields("the and for not but are was with this that from les des une est pas que qui dans sur par pour avec son ses aux ont sont elle cette ces mais tout fait comme plus") {
		pitfallStopWords[w] = true
	}
}

// pitfallWords is the set of the pitfall's words of three letters or more,
// lowercased, Markdown marks aside, stop words left out.
func pitfallWords(text string) map[string]bool {
	words := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-'
	}) {
		w = strings.Trim(w, "-")
		if len([]rune(w)) >= 3 && !pitfallStopWords[w] {
			words[w] = true
		}
	}
	return words
}
