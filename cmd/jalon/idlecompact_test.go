package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/a-lafon/jalon/internal/advisor"
)

func runIdle(t *testing.T, configPath, stdin string) string {
	t.Helper()
	var out bytes.Buffer
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	if err := runIdleCompact(context.Background(), []string{"-config", configPath}, strings.NewReader(stdin), &out, now); err != nil {
		t.Fatalf("idle-compact: %v", err)
	}
	return out.String()
}

func TestIdleCompactAnswersByTheGrowthAboveTheFloor(t *testing.T) {
	on := "context:\n  idle_compact_tokens: 50000\n"
	tests := map[string]struct {
		cfg    string
		floor  int
		tokens int
		want   string
	}{
		"off by default":       {"", 40_000, 300_000, ""},
		"below the growth":     {on, 40_000, 89_000, ""},
		"at the growth":        {on, 40_000, 90_000, "compact\n"},
		"advisor disabled":     {on + "  enabled: false\n", 40_000, 300_000, ""},
		"floor not yet kept":   {on, 0, 300_000, ""},
		"no size in the input": {on, 40_000, 0, ""},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			dir := useHome(t)
			if tt.floor > 0 {
				if err := advisor.SetFloor(dir, "s1", tt.floor); err != nil {
					t.Fatal(err)
				}
			}
			if got := runIdle(t, configWith(t, tt.cfg), statusInput("s1", tt.tokens)); got != tt.want {
				t.Errorf("output = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestIdleCompactLogsEachCompaction(t *testing.T) {
	dir := useHome(t)
	if err := advisor.SetFloor(dir, "s1", 40_000); err != nil {
		t.Fatal(err)
	}
	cfg := configWith(t, "context:\n  idle_compact_tokens: 50000\n")
	runIdle(t, cfg, statusInput("s1", 60_000)) // below: not logged
	runIdle(t, cfg, statusInput("s1", 120_000))

	data, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), ".jalon", "idle-compact.log"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 1 {
		t.Fatalf("log has %d lines, want 1: %q", len(lines), data)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"time": "2026-12-07T09:00:00Z", "session": "s1", "tokens": 120000.0, "floor": 40000.0}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("log %s = %v, want %v", k, got[k], v)
		}
	}
}
