package claudecode

import (
	"os"
	"testing"
	"time"
)

// FuzzScanTail checks that scanning the end of a transcript never panics. The
// window starts at an arbitrary offset, so the buffer is cut mid-line, and the
// prompt hook runs this on every prompt.
func FuzzScanTail(f *testing.F) {
	if b, err := os.ReadFile("../../transcript/testdata/session.jsonl"); err == nil {
		f.Add(b, "", false, "")
		f.Add(b[len(b)/2:], "", true, "")
	}
	f.Add([]byte("{\"type\":\"assistant\",\"message\":{\"usage\":{}}}\n"), "abc", true, "p1")
	f.Add([]byte("\n\n{\"type\":"), "", false, "")
	f.Add([]byte("{\"type\":\"user\",\"origin\":{\"kind\":\"human\"},\"promptId\":\"p1\"}\n{\"type\":\"attachment\",\"attachment\":{\"type\":\"hook_additional_context\",\"content\":[\"Jalon: context at 296K tokens.\"]}}\n"), "p1", true, "")
	f.Fuzz(func(t *testing.T, buf []byte, promptID string, typed bool, since string) {
		deadline := time.Now().Add(collectBudget)
		scanTail(buf, promptID, typed, typed, since, func() bool { return time.Now().After(deadline) })
	})
}
