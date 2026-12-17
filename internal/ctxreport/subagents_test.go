package ctxreport

import (
	"testing"
	"time"

	"github.com/a-lafon/jalon/internal/transcript"
)

// subagent is a subagent whose requests have these sizes, a minute apart.
func subagent(kind string, sizes ...int) transcript.Subagent {
	s := transcript.Subagent{Type: kind}
	for i, n := range sizes {
		s.Requests = append(s.Requests, transcript.Request{Time: t0.Add(time.Duration(i) * time.Minute), PromptTokens: n})
	}
	return s
}

func TestSubagentRuns(t *testing.T) {
	for name, tt := range map[string]struct {
		sizes                   []int
		startRead, beyond, peak int64
		past                    bool
	}{
		"one request":          {[]int{30_000}, 30_000, 0, 30_000, false},
		"never crosses":        {[]int{30_000, 100_000, 229_999}, 90_000, 0, 229_999, false},
		"crosses on its last":  {[]int{30_000, 100_000, 230_000}, 90_000, 200_000, 230_000, true},
		"crosses then goes on": {[]int{30_000, 240_000, 250_000}, 90_000, 430_000, 250_000, true},
		// A compaction brings it under its first size: that request re-reads
		// only its own size, and reads nothing above the first.
		"shrinks after a compaction": {[]int{30_000, 260_000, 20_000, 40_000}, 110_000, 240_000, 260_000, true},
	} {
		t.Run(name, func(t *testing.T) {
			s := SubagentsBetween([]transcript.Conversation{{Subagents: []transcript.Subagent{subagent("x", tt.sizes...)}}}, 200_000, t0, t0.Add(time.Hour))
			r := s.Runs[0]
			if r.StartRead != tt.startRead || r.Beyond != tt.beyond || int64(r.Peak) != tt.peak || (s.Past == 1) != tt.past {
				t.Errorf("run = %+v, past %d, want starting size %d, beyond %d, peak %d, past %v", r, s.Past, tt.startRead, tt.beyond, tt.peak, tt.past)
			}
			if s.StartRead != r.StartRead || (tt.past && s.Beyond != r.Beyond) || (!tt.past && s.Beyond != 0) {
				t.Errorf("sums = %+v, want this run's", s)
			}
		})
	}
}

func TestSubagentsBetweenSumsByType(t *testing.T) {
	late := subagent("Explore", 50_000)
	late.Requests[0].Time = t0.Add(2 * time.Hour)
	convs := []transcript.Conversation{
		{
			Requests:  []transcript.Request{{Time: t0, PromptTokens: 1_000_000}},
			Subagents: []transcript.Subagent{subagent("general-purpose", 10_000, 250_000), subagent("Explore", 20_000, 30_000), late},
		},
		{Subagents: []transcript.Subagent{subagent("", 5_000), subagent("Explore", 40_000)}},
	}
	s := SubagentsBetween(convs, 200_000, t0, t0.Add(time.Hour))
	if len(s.Runs) != 4 || s.Read != 355_000 || s.StartRead != 105_000 || s.MainRead != 1_000_000 ||
		s.Past != 1 || s.PastRead != 260_000 || s.Beyond != 240_000 {
		t.Fatalf("subagents = %+v", s)
	}
	want := []SubagentType{
		{Type: "general-purpose", Runs: 1, Read: 260_000, StartRead: 20_000},
		{Type: "Explore", Runs: 2, Read: 90_000, StartRead: 80_000},
		{Type: "", Runs: 1, Read: 5_000, StartRead: 5_000},
	}
	if len(s.Types) != len(want) {
		t.Fatalf("types = %+v, want %+v", s.Types, want)
	}
	for i := range want {
		if s.Types[i] != want[i] {
			t.Errorf("types[%d] = %+v, want %+v", i, s.Types[i], want[i])
		}
	}
}
