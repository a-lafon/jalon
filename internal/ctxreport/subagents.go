package ctxreport

import (
	"sort"
	"time"

	"github.com/a-lafon/jalon/internal/transcript"
)

// SubagentRun is one subagent, by the sizes of its requests.
type SubagentRun struct {
	// Time is the time of its first request.
	Time time.Time
	Type string
	// Requests is its number of requests; First and Peak the prompt tokens of
	// its first and largest; Read the prompt tokens of all of them.
	Requests, First, Peak int
	Read                  int64
	// StartRead is the part of Read that is its first request's size read again
	// at each request, a request counting no more than its own size, which a
	// compaction can bring under it. Beyond is the prompt tokens above its first
	// request's size, from the request that went past the advice threshold on,
	// 0 when none did.
	StartRead, Beyond int64
	// Tools counts its tool calls by tool name.
	Tools map[string]int
}

// SubagentType sums the subagents of one agent type.
type SubagentType struct {
	Type            string
	Runs            int
	Read, StartRead int64
}

// Subagents sums the subagents of a period.
type Subagents struct {
	// Runs are the subagents that started in the period, the most read first,
	// and Types the same by agent type, the most read first.
	Runs  []SubagentRun
	Types []SubagentType
	// Read is the prompt tokens they read, StartRead the part of it that was
	// their starting size read again, PastRead the part read by the Past
	// subagents that went past the advice threshold, Beyond what those read
	// above their first request from the threshold on. MainRead is the prompt
	// tokens of the main conversations' requests in the period.
	Read, StartRead, PastRead, Beyond, MainRead int64
	Past                                        int
}

// SubagentsBetween sums the subagents whose first request falls in [from, to),
// of every conversation, and the main conversations' prompt tokens read in it.
// A subagent went past the threshold at its first request at least
// adviseTokens above its first one, as the advisor counts a conversation.
func SubagentsBetween(convs []transcript.Conversation, adviseTokens int, from, to time.Time) Subagents {
	in := func(t time.Time) bool { return !t.Before(from) && t.Before(to) }
	var s Subagents
	types := map[string]*SubagentType{}
	for _, c := range convs {
		for _, r := range c.Requests {
			if in(r.Time) {
				s.MainRead += int64(r.PromptTokens)
			}
		}
		for _, sub := range c.Subagents {
			if len(sub.Requests) == 0 || !in(sub.Requests[0].Time) {
				continue
			}
			run := SubagentRun{Time: sub.Requests[0].Time, Type: sub.Type, Requests: len(sub.Requests), First: sub.Requests[0].PromptTokens, Tools: sub.Tools}
			past := false
			for _, r := range sub.Requests {
				run.Peak = max(run.Peak, r.PromptTokens)
				run.Read += int64(r.PromptTokens)
				run.StartRead += int64(min(run.First, r.PromptTokens))
				past = past || r.PromptTokens-run.First >= adviseTokens
				if past {
					run.Beyond += int64(max(r.PromptTokens-run.First, 0))
				}
			}
			s.Runs = append(s.Runs, run)
			s.Read += run.Read
			s.StartRead += run.StartRead
			if past {
				s.Past++
				s.PastRead += run.Read
				s.Beyond += run.Beyond
			}
			t := types[run.Type]
			if t == nil {
				t = &SubagentType{Type: run.Type}
				types[run.Type] = t
			}
			t.Runs++
			t.Read += run.Read
			t.StartRead += run.StartRead
		}
	}
	sort.SliceStable(s.Runs, func(i, j int) bool { return s.Runs[i].Read > s.Runs[j].Read })
	for _, t := range types {
		s.Types = append(s.Types, *t)
	}
	sort.Slice(s.Types, func(i, j int) bool {
		if s.Types[i].Read != s.Types[j].Read {
			return s.Types[i].Read > s.Types[j].Read
		}
		return s.Types[i].Type < s.Types[j].Type
	})
	return s
}
