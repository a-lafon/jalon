package advisor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 10, 12, 9, 0, 0, 0, time.UTC)

func TestRecordAndLoad(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sessions")
	if _, ok := Load(dir, "s1"); ok {
		t.Fatal("a session with no file must not load")
	}
	if err := Record(dir, "s1", 120_000, t0, "", false, false); err != nil {
		t.Fatal(err)
	}
	got, ok := Load(dir, "s1")
	if !ok || got.Size != 120_000 || got.LastAdvised != 0 || !got.Recorded.Equal(t0) {
		t.Errorf("state = %+v, %v", got, ok)
	}
}

func TestStatePermissionsAndNoLeftovers(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sessions")
	if err := Record(dir, "s1", 1, t0, "", false, false); err != nil {
		t.Fatal(err)
	}
	if err := MarkAdvised(dir, "s1", 1, t0, "", ""); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Errorf("dir mode = %v, want 0700", fi.Mode().Perm())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != "s1.json" {
		t.Fatalf("folder holds %v, want only s1.json (no temp files)", entries)
	}
	if fi, _ := entries[0].Info(); fi.Mode().Perm() != 0o600 {
		t.Errorf("file mode = %v, want 0600", fi.Mode().Perm())
	}
}

func TestUnsafeSessionIDsAreIgnored(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "sessions")
	for _, id := range []string{"", "../x", "a/b", "..", "a.b", `a\b`, "a b", "é"} {
		if SafeSessionID(id) {
			t.Errorf("%q must be unsafe", id)
		}
		if Record(dir, id, 1, t0, "", false, false) == nil || MarkAdvised(dir, id, 1, t0, "", "") == nil || MarkReminded(dir, id, "") == nil {
			t.Errorf("%q: a write must be refused", id)
		}
		if _, ok := Load(dir, id); ok {
			t.Errorf("%q: loaded", id)
		}
	}
	if _, err := os.Stat(root + "/x.json"); err == nil {
		t.Error("a file escaped the state folder")
	}
	for _, id := range []string{"3f2a-91bc_X", "abc"} {
		if !SafeSessionID(id) {
			t.Errorf("%q must be safe", id)
		}
	}
}

func TestMarkAdvisedKeepsTheSizeAndRecordKeepsTheStep(t *testing.T) {
	dir := t.TempDir()
	Record(dir, "s", 210_000, t0, "", false, false)
	MarkAdvised(dir, "s", 210_000, t0, "", "")
	Record(dir, "s", 260_000, t0.Add(time.Minute), "", false, false)
	got, _ := Load(dir, "s")
	if got.Size != 260_000 || got.LastAdvised != 210_000 {
		t.Errorf("state = %+v, want size 260000 and last advised 210000", got)
	}
}

func TestMarkAdvisedRecordsTheVersion(t *testing.T) {
	dir := t.TempDir()
	MarkAdvised(dir, "s", 210_000, t0, "", "0.6.0")
	if got, _ := Load(dir, "s"); got.Version != "0.6.0" {
		t.Errorf("state = %+v, want the version that advised", got)
	}
}

func TestSetHandoffKeepsTheRestAndRecordKeepsTheHandoff(t *testing.T) {
	dir := t.TempDir()
	Record(dir, "s", 210_000, t0, "", false, false)
	MarkAdvised(dir, "s", 210_000, t0, "", "")
	if err := SetHandoff(dir, "s", "p.md", "r4sefxw4", "2026-10-12-0900-r4sefxw4"); err != nil {
		t.Fatal(err)
	}
	Record(dir, "s", 260_000, t0.Add(time.Minute), "", false, false)
	got, _ := Load(dir, "s")
	want := Session{Size: 260_000, Recorded: t0.Add(time.Minute), LastAdvised: 210_000,
		Parent: "p.md", Thread: "r4sefxw4", Proposed: "2026-10-12-0900-r4sefxw4"}
	if got != want {
		t.Errorf("state = %+v, want %+v", got, want)
	}
	if SetHandoff(dir, "../x", "", "", "") == nil {
		t.Error("an unsafe session id was written")
	}
}

func TestStateWithoutHandoffHasNoHandoffFields(t *testing.T) {
	dir := t.TempDir()
	Record(dir, "s", 210_000, t0, "", false, false)
	MarkAdvised(dir, "s", 210_000, t0, "", "")
	b, _ := os.ReadFile(filepath.Join(dir, "s.json"))
	if want := `{"size":210000,"recorded":"2026-10-12T09:00:00Z","last_advised":210000}`; string(b) != want {
		t.Errorf("state file = %s, want %s", b, want)
	}
}

func TestPromptIDsAreWrittenByTheirOwnWritesAndKeptByTheOthers(t *testing.T) {
	dir := t.TempDir()
	Record(dir, "s", 210_000, t0, "p1", false, false)
	MarkAdvised(dir, "s", 210_000, t0, "p1", "")
	SetFloor(dir, "s", 50_000)
	SetHandoff(dir, "s", "", "r4sefxw4", "2026-10-12/0900-r4sefxw4")
	MarkReminded(dir, "s", "p1")
	if got, _ := Load(dir, "s"); got.Prompt != "p1" || got.AdvisedPrompt != "p1" || got.RemindedPrompt != "p1" || got.Floor != 50_000 {
		t.Errorf("state = %+v, want prompt, advised and reminded prompt p1", got)
	}
	Record(dir, "s", 220_000, t0, "p2", false, false)
	if got, _ := Load(dir, "s"); got.Prompt != "p2" || got.AdvisedPrompt != "p1" || got.RemindedPrompt != "p1" {
		t.Errorf("state = %+v, want prompt p2 and advised and reminded prompt p1 kept", got)
	}
}

func TestTypedIsRecordedOnce(t *testing.T) {
	dir := t.TempDir()
	Record(dir, "s", 100_000, t0, "p1", false, false)
	if got, _ := Load(dir, "s"); got.Typed {
		t.Error("a session no typed prompt showed in is typed")
	}
	Record(dir, "s", 110_000, t0, "p2", true, false)
	Record(dir, "s", 120_000, t0, "p3", false, false)
	MarkAdvised(dir, "s", 120_000, t0, "p3", "")
	if got, _ := Load(dir, "s"); !got.Typed {
		t.Error("the session lost its typed prompt")
	}
}

func TestStateWrittenBeforePromptIDsLoads(t *testing.T) {
	dir := t.TempDir()
	old := `{"size":210000,"recorded":"2026-10-12T09:00:00Z","last_advised":210000,"floor":50000,"thread":"r4sefxw4"}`
	if err := os.WriteFile(filepath.Join(dir, "s.json"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	got, ok := Load(dir, "s")
	if !ok || got.Prompt != "" || got.AdvisedPrompt != "" || got.LastAdvised != 210_000 || got.Thread != "r4sefxw4" {
		t.Errorf("state = %+v, %v", got, ok)
	}
	// A client without prompt IDs leaves none in the file.
	Record(dir, "s", 220_000, t0, "", false, false)
	if b, _ := os.ReadFile(filepath.Join(dir, "s.json")); strings.Contains(string(b), "prompt") {
		t.Errorf("state file = %s, want no prompt fields", b)
	}
}

func TestStepResetsWhenTheSizeFallsUnderHalf(t *testing.T) {
	dir := t.TempDir()
	Record(dir, "s", 320_000, t0, "", false, false)
	MarkAdvised(dir, "s", 320_000, t0, "", "")
	Record(dir, "s", 160_000, t0, "", false, false) // exactly half: not a reset
	if got, _ := Load(dir, "s"); got.LastAdvised != 320_000 {
		t.Errorf("at half: last advised = %d, want it kept", got.LastAdvised)
	}
	Record(dir, "s", 18_000, t0, "", false, false)
	if got, _ := Load(dir, "s"); got.Size != 18_000 || got.LastAdvised != 0 {
		t.Errorf("after compaction: %+v", got)
	}
}

// The two signals of a compaction: the one the caller saw in the client's
// record, and the size that fell under half. Either resets the step.
func TestStepResetsOnEitherSignalOfACompaction(t *testing.T) {
	tests := map[string]struct {
		size      int
		compacted bool
		want      int
	}{
		"boundary only": {290_000, true, 0},
		"halving only":  {77_000, false, 0},
		"both":          {77_000, true, 0},
		"neither":       {290_000, false, 274_000},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			Record(dir, "s", 293_000, t0, "p0", false, false)
			MarkAdvised(dir, "s", 274_000, t0, "p0", "")
			if err := Record(dir, "s", tt.size, t0.Add(time.Minute), "p1", false, tt.compacted); err != nil {
				t.Fatal(err)
			}
			if got, _ := Load(dir, "s"); got.LastAdvised != tt.want || got.Size != tt.size {
				t.Errorf("state = %+v, want last advised %d and size %d", got, tt.want, tt.size)
			}
		})
	}
}

func TestSweepDeletesOnlyOldStateFiles(t *testing.T) {
	dir := t.TempDir()
	Record(dir, "old", 1, t0.Add(-8*24*time.Hour), "", false, false)
	Record(dir, "fresh", 1, t0.Add(-6*24*time.Hour), "", false, false)
	os.WriteFile(filepath.Join(dir, "corrupt.json"), []byte("{"), 0o600)
	os.Chtimes(filepath.Join(dir, "corrupt.json"), t0.Add(-9*24*time.Hour), t0.Add(-9*24*time.Hour))
	os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("keep"), 0o600)
	Sweep(dir, t0, 7*24*time.Hour)
	for name, want := range map[string]bool{"old.json": false, "corrupt.json": false, "fresh.json": true, "notes.txt": true} {
		if _, err := os.Stat(filepath.Join(dir, name)); (err == nil) != want {
			t.Errorf("%s exists = %v, want %v", name, err == nil, want)
		}
	}
	Sweep(filepath.Join(dir, "missing"), t0, time.Hour) // no folder: no panic
}

func TestSubagentStateIsItsOwnFileSweptLikeASession(t *testing.T) {
	dir := t.TempDir()
	session := "6c0e5f2a-0000-4000-8000-000000000001"
	old, fresh := SubagentID(session, "a1b2c3"), SubagentID(session, "d4e5f6")
	if !SafeSessionID(old) {
		t.Fatalf("%q is not a safe state ID", old)
	}
	Record(dir, session, 1, t0, "", false, false)
	Record(dir, old, 1, t0.Add(-8*24*time.Hour), "", false, false)
	Record(dir, fresh, 1, t0, "", false, false)
	Sweep(dir, t0, 7*24*time.Hour)
	for id, want := range map[string]bool{session: true, old: false, fresh: true} {
		if _, ok := Load(dir, id); ok != want {
			t.Errorf("%s kept = %v, want %v", id, ok, want)
		}
	}
}

func TestSweepTouchesNothingButOldStateAndTempFiles(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "sessions")
	old := t0.Add(-30 * 24 * time.Hour)
	for path, content := range map[string]string{
		"config.yaml":              "context:\n",
		"sessions/s1.json":         `{"size":1,"recorded":"2026-09-01T00:00:00Z"}`,
		"sessions/sub/s2.json":     `{"size":1,"recorded":"2026-09-01T00:00:00Z"}`,
		"sessions/notes.txt":       "keep",
		"sessions/.tmp-123":        "keep",
		"sessions/.tmp-456":        "{",
		"handoffs/2026-09-01/a.md": "keep",
	} {
		p := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		os.Chtimes(p, old, old)
	}
	// A fresh temporary file may be a write in progress; an old one is a leftover.
	os.Chtimes(filepath.Join(dir, ".tmp-123"), t0, t0)
	Sweep(dir, t0, 7*24*time.Hour)
	left := map[string]bool{}
	filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(root, p)
			left[rel] = true
		}
		return nil
	})
	want := map[string]bool{"config.yaml": true, "sessions/sub/s2.json": true, "sessions/notes.txt": true, "sessions/.tmp-123": true, "handoffs/2026-09-01/a.md": true}
	if len(left) != len(want) {
		t.Errorf("files left = %v, want %v", left, want)
	}
	for p := range want {
		if !left[p] {
			t.Errorf("%s was deleted", p)
		}
	}
}
