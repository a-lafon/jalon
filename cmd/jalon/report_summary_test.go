package main

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/a-lafon/jalon/internal/ctxreport"
)

func TestGoldenSummary(t *testing.T) {
	at := func(d, h int) time.Time { return time.Date(2026, 10, d, h, 0, 0, 0, time.Local) }
	im := ctxreport.Impact{
		Resets: []ctxreport.Reset{
			{Kind: ctxreport.KindHandoff, Time: at(12, 10), NotReRead: 30_000_000, Advised: true},
			{Kind: ctxreport.KindCompaction, Time: at(13, 10), NotReRead: 10_000_000},
		},
		// One advice was shown, one never was.
		Advices:    []ctxreport.GivenAdvice{{Time: at(12, 9), FollowedBy: ctxreport.KindHandoff, Rendered: true}, {Time: at(13, 9)}},
		PromptRead: 60_000_000,
	}
	sim := ctxreport.Result{
		Resets: []ctxreport.SimReset{
			{Kind: ctxreport.KindHandoff, Time: at(12, 10), File: "/t/a.jsonl", Advised: true, Lead: 12, Beyond: 4_200_000},
			{Kind: ctxreport.KindHandoff, Time: at(12, 15), File: "/t/b.jsonl", Advised: true, Lead: 19, Beyond: 9_800_000},
			{Kind: ctxreport.KindHandoff, Time: at(13, 9), File: "/t/c.jsonl", Advised: true, Lead: 10, Beyond: 600_000},
			{Kind: ctxreport.KindCompaction, Time: at(13, 10), File: "/t/a.jsonl", Advised: true, Lead: 11, Beyond: 2_000_000},
			{Kind: ctxreport.KindHandoff, Time: at(14, 10), File: "/t/a.jsonl", Advised: true, Lead: 0, Beyond: 21_000},
			{Kind: ctxreport.KindHandoff, Time: at(14, 11), File: "/t/b.jsonl", Advised: true, Lead: 1, Beyond: 5_000},
			{Kind: ctxreport.KindHandoff, Time: at(14, 12), File: "/t/b.jsonl", Advised: true, Lead: 4, Beyond: 300_000},
			{Kind: ctxreport.KindCompaction, Time: at(15, 10), File: "/t/c.jsonl"},
		},
		Advices: make([]ctxreport.Advice, 9),
		// One the conversation went on past, one it ended at.
		Unfollowed: []ctxreport.Advice{{Outlived: true}, {}},
		Floors: []ctxreport.Floor{
			floor("/t/-home-me-alpha", "~/alpha", 0, 55_000, 10_000_000, 4_000_000),
			floor("/t/-home-me-beta", "~/beta", 1, 40_000, 10_000_000, 1_000_000),
		},
	}
	sim.Resets[0].Prompts = []string{"go", "and the tests?"}
	for i := range 17 {
		sim.Resets[1].Prompts = append(sim.Resets[1].Prompts, fmt.Sprintf("step %d", i+1))
	}
	subs := ctxreport.Subagents{Runs: make([]ctxreport.SubagentRun, 6), Read: 8_000_000, PastRead: 3_000_000, Past: 2}
	at2 := map[string]where{
		"/t/a.jsonl": {"~/alpha", "11111111-aaaa"},
		"/t/b.jsonl": {"~/beta", "22222222-bbbb"},
		"/t/c.jsonl": {"~/alpha", "33333333-cccc"},
	}
	// 3 cold returns did not read 600K of 20M prompt tokens from the cache.
	rs := ctxreport.Returns{Cold: []ctxreport.ColdReturn{{NotRead: 289_000}, {NotRead: 211_000}, {NotRead: 100_000}}, PromptRead: 20_000_000}
	var out bytes.Buffer
	printSummary(&out, "Summary", im, sim, subs, rs, at2, 200_000)
	checkGolden(t, "context-report-summary.golden", out.String())

	out.Reset()
	printSummary(&out, "Summary", ctxreport.Impact{}, ctxreport.Result{}, ctxreport.Subagents{}, ctxreport.Returns{}, nil, 200_000)
	checkGolden(t, "context-report-summary-empty.golden", out.String())
}

func TestContextReportSummaryOnly(t *testing.T) {
	var out bytes.Buffer
	if err := runContextReport(context.Background(), []string{"-config", configWith(t, ""), "-summary", "-transcripts", t.TempDir()}, &out); err != nil {
		t.Fatal(err)
	}
	report := out.String()
	if !strings.Contains(report, "\nSummary\n") || strings.Contains(report, "Impact (") || strings.Contains(report, "Starting size of") {
		t.Errorf("want the summary and no section:\n%s", report)
	}
}

func TestMootAdviceIsNotNeverShown(t *testing.T) {
	im := ctxreport.Impact{Advices: []ctxreport.GivenAdvice{{Rendered: true}, {}, {Moot: true}}}
	if got := missedAdvices(im); got != 1 {
		t.Errorf("missedAdvices = %d, want 1: the moot one is not missed", got)
	}
	var out bytes.Buffer
	printImpact(&out, im)
	if !strings.Contains(out.String(), "never shown 1 (") || !strings.Contains(out.String(), "; moot 1 (") {
		t.Errorf("impact line = %q, want 1 never shown and 1 moot", out.String())
	}
}
