package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/a-lafon/jalon/internal/config"
)

// runIdleCompact answers the mod's timer, which runs it shortly before the
// prompt cache of a conversation left idle expires, with the status line's
// input on stdin: it prints "compact" when context.idle_compact_tokens is on
// and the context has grown that much above the session's floor, and nothing
// otherwise or on any error. The rule stays in the binary, as the pole's does.
// Each "compact" it prints is appended to ~/.jalon/idle-compact.log, so the
// option can be measured against the transcripts.
func runIdleCompact(ctx context.Context, args []string, stdin io.Reader, out io.Writer, now time.Time) error {
	flags := flag.NewFlagSet("idle-compact", flag.ContinueOnError)
	configPath := flags.String("config", config.DefaultPath(), "path to the config file")
	clientName := flags.String("client", defaultClient, "coding agent that runs the mod")
	if err := flags.Parse(args); err != nil {
		return err
	}
	adapter, err := clientFor(*clientName)
	if err != nil {
		fmt.Fprintln(stderr, "jalon:", err)
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(stdin, 1<<20))
	if err != nil {
		return nil
	}
	size, session, ok := adapter.StatusSize(raw)
	if !ok {
		return nil
	}
	b := bounded(ctx, statuslineTimeout, func() []byte {
		cfg, loaded := loadConfig(flags, *configPath)
		if !loaded || !cfg.Context.Enabled || cfg.Context.IdleCompactTokens == 0 {
			return nil
		}
		// Until a hook has kept the floor the growth is unknown: no compaction.
		floor := sessionFloor(session)
		if floor == 0 || size-floor < cfg.Context.IdleCompactTokens {
			return nil
		}
		logIdleCompact(session, size, floor, now)
		return []byte("compact\n")
	})
	_, _ = out.Write(b)
	return nil
}

// logIdleCompact appends one JSON line to ~/.jalon/idle-compact.log; a failure
// to write it does not stop the compaction.
func logIdleCompact(session string, size, floor int, now time.Time) {
	dir, err := sessionsDir()
	if err != nil {
		return
	}
	line, err := json.Marshal(map[string]any{"time": now.UTC().Format(time.RFC3339), "session": session, "tokens": size, "floor": floor})
	if err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(filepath.Dir(dir), "idle-compact.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(line, '\n'))
}
