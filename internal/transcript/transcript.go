// Package transcript reads the session transcripts that Claude Code keeps under
// ~/.claude/projects. The format is internal to Claude Code and changes between
// versions, so the reader keeps only what the context report needs, skips what
// it cannot interpret and counts it, so a format change shows up as low coverage
// instead of wrong numbers. It keeps sizes, the paths of handoff files, the
// working directory, the start of each prompt a person typed, and the names of
// the tools, hooks and MCP servers the first request was made of, no other
// conversation text.
package transcript

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/a-lafon/jalon/internal/advisor"
	"github.com/a-lafon/jalon/internal/handoff"
)

// Conversation is the main thread of one session file. Subagent entries
// (sidechains) are left out: they run in their own context.
type Conversation struct {
	File string
	// Project is the folder the file is in, and Cwd the working directory of
	// its first entry that has one.
	Project, Cwd string
	// Turns are the user turns that got an answer, in order.
	Turns []Turn
	// Requests are the API requests of the assistant, in order.
	Requests []Request
	// Blocks are the sizes of the messages that make up the context, in order.
	Blocks []Block
	// Compactions are the compactions found in this file, in order.
	Compactions []Compaction
	// Human is the number of user prompts that a person typed (origin kind
	// "human"). A conversation with none was driven by a program, such as an
	// SDK script, and nobody can /compact it.
	Human int
	// SessionID is the session ID in the file name, <id>.jsonl. Sessions are
	// the distinct session IDs its entries carry, in order.
	SessionID string
	Sessions  []string
	// Advices are the advice the hooks gave, in order.
	Advices []Advice
	// Resume is set when the first prompt a person typed names a handoff file.
	Resume *Resume
	// Writes are the Write tool uses of the main thread on a handoff file.
	Writes []Write
	// Subagents are the subagents of the session, read from their own files.
	Subagents []Subagent
	// Start is what its first request was made of, and Calls the number of
	// tool calls of the main thread by tool name.
	Start Start
	Calls map[string]int
}

// Start is what the first request of a conversation was made of, as far as the
// transcript holds it. Sizes are characters of the JSON Claude Code recorded,
// an estimate of the weight of each part, not tokens.
type Start struct {
	// Chars is the size of the whole request: its system prompt, its tool
	// definitions and its messages, 0 when the transcript does not hold them.
	Chars int
	// Parts are the components found, merged by kind and name.
	Parts []Part
}

// Part is one component of a first request.
type Part struct {
	// Kind is one of the Part constants; Name tells which one for a tool, a
	// hook, an MCP server or another attachment, "" for the others.
	Kind, Name string
	Chars      int
}

// The kinds of Part. The system prompt and the tools come from the request's
// shape record, the others from the entries written before the request.
const (
	PartSystem       = "system prompt"
	PartTool         = "tool"
	PartHook         = "hook output"
	PartSkills       = "skills list"
	PartAgents       = "agents list"
	PartDeferred     = "deferred tool names"
	PartMCP          = "MCP instructions"
	PartInstructions = "CLAUDE.md and instructions"
	PartMemory       = "memory"
	PartPrompt       = "first prompt"
	PartOther        = "attachment"
)

// Subagent is one subagent of a conversation, of which only the requests are
// kept: their Turn is always 0.
type Subagent struct {
	// Type is the agentType of its meta file, "" when unknown.
	Type     string
	Requests []Request
}

// Advice is an advice a hook gave: the prompt hook's system message, or the
// reason the stop hook blocked the end of a turn with.
type Advice struct {
	UUID string
	Time time.Time
	// Turn is the index in Turns of the turn whose reply holds it: the prompt it
	// was given at, or the turn whose end it was given at. Request is the number
	// of requests made before it.
	Turn, Request int
	// Rendered is set when an assistant message after it, before the next advice
	// or compaction, held the recommendation section the advice asked for, the
	// path of the handoff it proposed, or a compact line: the reset the advice
	// recommends reached the user, with or without its section. When it is not,
	// the user never saw the advice.
	Rendered bool
	// Moot is set when a compaction came before any assistant text answered
	// the advice: the compaction took its place, so it was not missed.
	Moot bool
	// Handoff is the handoff name prefix the advice proposed, with its day
	// folder (2026-12-04/1016-yno504jm), "" when its text was not found.
	Handoff string
	// replied is set once an assistant message with text came after it.
	replied bool
}

// Resume is a prompt that resumes from a handoff file.
type Resume struct {
	Path string
	Time time.Time
	// Turn is the index in Turns of the prompt, and Request the index in Requests
	// of the first request that answered it.
	Turn, Request int
}

// Write is a Write tool use on a handoff file.
type Write struct {
	Path string
	Time time.Time
}

// Turn is a user prompt, with the prompt size of the first request it caused.
type Turn struct {
	Time         time.Time
	PromptTokens int
	// Block is the index in Blocks of the prompt itself.
	Block int
	// Request is the index in Requests of the first request that answered it,
	// that is the number of requests made before it.
	Request int
	// Advisable is set when the prompt hook would act on the prompt: the hook
	// takes it for typed, and a person typed a prompt earlier in the
	// conversation, since the hook runs before its prompt reaches the transcript.
	Advisable bool
	// Human is set when a person typed the prompt itself (origin kind "human"),
	// the turns the stop hook acts on.
	Human bool
	// Prompt is the start of a prompt a person typed, on one line, "" for others.
	Prompt string
}

// promptRunes is the length of the start of a typed prompt that a Turn keeps.
const promptRunes = 120

// Request is one assistant API request.
type Request struct {
	Time         time.Time
	Turn         int // index into Turns
	PromptTokens int
	// CacheRead is the part of PromptTokens read from the cache.
	CacheRead int
}

// Block is the size in bytes of one message of the context.
type Block struct {
	Turn       int // index of the user turn it belongs to
	Bytes      int
	ToolResult bool
	// Request is the number of requests made before this block, so a block
	// seen later is Request positions older.
	Request int
}

// Compaction is a compact_boundary entry. The After fields locate it in the
// conversation: how many turns, requests and blocks came before it.
type Compaction struct {
	UUID          string
	Time          time.Time
	Trigger       string
	PreTokens     int
	AfterTurns    int
	AfterRequests int
	AfterBlocks   int
}

// Coverage counts what the reader did with the lines it saw.
type Coverage struct {
	// Found is the number of transcript files ReadDir saw, before the time
	// filter; Files the number read.
	Found, Files int
	// Read is the number of non-empty lines. Interpreted lines fed the
	// conversation, Ignored lines are known and unused (bookkeeping entries,
	// subagents, duplicates), Skipped lines could not be interpreted.
	Read, Interpreted, Ignored, Skipped int
	// Compactions counts distinct compactions, by uuid.
	Compactions int
}

// SkippedShare is the share of read lines that could not be interpreted.
func (c Coverage) SkippedShare() float64 {
	if c.Read == 0 {
		return 0
	}
	return float64(c.Skipped) / float64(c.Read)
}

// ignoredTypes are the entry types seen in transcripts that carry no context
// size. A type that is neither here nor interpreted is counted as skipped. An
// attachment is interpreted when it is an advice of a hook, and the api-request
// entries when they describe the first request.
var ignoredTypes = map[string]bool{
	"attachment": true, "queue-operation": true, "ai-title": true, "last-prompt": true,
	"file-history-snapshot": true, "file-history-delta": true, "mode": true,
	"cost-state": true, "atis-latch": true, "progress": true, "summary": true,
	"permission-mode": true, "custom-title": true, "agent-name": true,
	"api-request": true, "api-request-blob": true, "api-request-shape": true,
}

// Reader reads transcript files and deduplicates compactions across them.
type Reader struct {
	Coverage Coverage
	// Typed is the prompt hook's own test of a prompt's text, set by the caller
	// so this package does not depend on the client adapter. Nil takes every
	// prompt for typed.
	Typed func(prompt string) bool
	seen  map[string]bool
}

// NewReader returns a Reader with empty coverage.
func NewReader() *Reader { return &Reader{seen: map[string]bool{}} }

// ReadDir reads every <dir>/<project>/<session>.jsonl and <dir>/<session>.jsonl
// whose file was modified at or after since (the zero time reads them all),
// oldest first. The second layout is one project's folder.
func (r *Reader) ReadDir(dir string, since time.Time) ([]Conversation, error) {
	var paths []string
	for _, pattern := range []string{filepath.Join(dir, "*", "*.jsonl"), filepath.Join(dir, "*.jsonl")} {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			return nil, err
		}
		paths = append(paths, matches...)
	}
	type file struct {
		path string
		mod  time.Time
	}
	var files []file
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		r.Coverage.Found++
		if info.ModTime().Before(since) {
			continue
		}
		files = append(files, file{p, info.ModTime()})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.Before(files[j].mod) })

	var out []Conversation
	for _, f := range files {
		c, err := r.ReadFile(f.path)
		if errors.Is(err, fs.ErrNotExist) {
			continue // deleted since it was listed
		}
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// openFile opens a session file; tests replace it.
var openFile = os.Open

// ReadFile reads one session file.
func (r *Reader) ReadFile(path string) (Conversation, error) {
	f, err := openFile(path)
	if err != nil {
		return Conversation{}, err
	}
	defer f.Close()
	c, err := r.Read(path, f)
	if err != nil {
		return c, err
	}
	c.Subagents, err = r.readSubagents(path)
	return c, err
}

// readSubagents reads the subagent files of a session file, in name order:
// <session>/subagents/agent-*.jsonl, each with its .meta.json.
func (r *Reader) readSubagents(session string) ([]Subagent, error) {
	paths, err := filepath.Glob(filepath.Join(strings.TrimSuffix(session, ".jsonl"), "subagents", "agent-*.jsonl"))
	if err != nil {
		return nil, err
	}
	var out []Subagent
	for _, p := range paths {
		f, err := openFile(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue // deleted since it was listed
		}
		if err != nil {
			return nil, err
		}
		s, err := r.readSubagent(p, f)
		f.Close()
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

// readSubagent reads the requests of one subagent file.
func (r *Reader) readSubagent(path string, rd io.Reader) (Subagent, error) {
	var s Subagent
	if raw, err := os.ReadFile(strings.TrimSuffix(path, ".jsonl") + ".meta.json"); err == nil {
		var meta struct {
			AgentType string `json:"agentType"`
		}
		if json.Unmarshal(raw, &meta) == nil {
			s.Type = meta.AgentType
		}
	}
	br := bufio.NewReaderSize(rd, 1<<20)
	for {
		line, err := br.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) > 0 {
			r.Coverage.Read++
			var e entry
			switch {
			case json.Unmarshal(line, &e) != nil || e.Type == "":
				r.Coverage.Skipped++
			case e.Type == "assistant":
				var m message
				ts, tsErr := time.Parse(time.RFC3339Nano, e.Timestamp)
				if tsErr != nil || json.Unmarshal(e.Message, &m) != nil {
					r.Coverage.Skipped++
					break
				}
				r.Coverage.Interpreted++
				// Another content block of a request already counted, here or in
				// the copy of this subagent that a /clear leaves in the next session.
				if m.Usage == nil || (m.ID != "" && r.seen["msg:"+m.ID]) {
					break
				}
				if prompt := m.Usage.Input + m.Usage.CacheRead + m.Usage.CacheCreate; prompt > 0 {
					r.seen["msg:"+m.ID] = m.ID != ""
					s.Requests = append(s.Requests, Request{Time: ts, PromptTokens: prompt, CacheRead: m.Usage.CacheRead})
				}
			case e.Type == "user" || e.Type == "system" || ignoredTypes[e.Type]:
				r.Coverage.Ignored++
			default:
				r.Coverage.Skipped++
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return s, nil
			}
			return s, fmt.Errorf("read %s: %w", path, err)
		}
	}
}

// entry is the part of a transcript line the reader looks at.
type entry struct {
	Type             string `json:"type"`
	Subtype          string `json:"subtype"`
	UUID             string `json:"uuid"`
	Timestamp        string `json:"timestamp"`
	IsSidechain      bool   `json:"isSidechain"`
	IsMeta           bool   `json:"isMeta"`
	IsCompactSummary bool   `json:"isCompactSummary"`
	SessionID        string `json:"sessionId"`
	Cwd              string `json:"cwd"`
	Origin           *struct {
		Kind string `json:"kind"`
	} `json:"origin"`
	Message    json.RawMessage `json:"message"`
	Attachment *struct {
		Type          string          `json:"type"`
		HookEvent     string          `json:"hookEvent"`
		Content       json.RawMessage `json:"content"`
		BlockingError *struct {
			BlockingError string `json:"blockingError"`
		} `json:"blockingError"`
	} `json:"attachment"`
	CompactMetadata *struct {
		Trigger   string `json:"trigger"`
		PreTokens int    `json:"preTokens"`
	} `json:"compactMetadata"`
}

type message struct {
	ID      string          `json:"id"`
	Content json.RawMessage `json:"content"`
	Usage   *struct {
		Input       int `json:"input_tokens"`
		CacheRead   int `json:"cache_read_input_tokens"`
		CacheCreate int `json:"cache_creation_input_tokens"`
	} `json:"usage"`
}

// Read reads one session from rd. name is only kept as the conversation's File.
func (r *Reader) Read(name string, rd io.Reader) (Conversation, error) {
	r.Coverage.Files++
	conv := Conversation{File: name, Project: filepath.Dir(name), SessionID: strings.TrimSuffix(filepath.Base(name), ".jsonl")}
	br := bufio.NewReaderSize(rd, 1<<20)

	var pending *Turn // a user prompt that has not been answered yet
	lastMessageID := ""
	start := &startReader{shapes: map[string][]Part{}, blobs: map[string]int{}}
	for {
		line, err := br.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) > 0 {
			r.Coverage.Read++
			var e entry
			switch {
			case json.Unmarshal(line, &e) != nil || e.Type == "":
				r.Coverage.Skipped++
			case !start.done && start.read(&conv, e, line):
				r.Coverage.Interpreted++
			default:
				if e.Type == "assistant" && !e.IsSidechain {
					start.done = true // the first request was answered
				}
				r.add(&conv, &pending, &lastMessageID, e)
			}
		}
		if err != nil {
			if conv.Resume != nil && conv.Resume.Path == "" {
				conv.Resume = nil // a /jalon-resume that picked no handoff
			}
			if errors.Is(err, io.EOF) {
				return conv, nil
			}
			return conv, fmt.Errorf("read %s: %w", name, err)
		}
	}
}

// startReader collects what the first request of a conversation is made of,
// from the entries written before it: the request's shape (system prompt and
// tool definitions, by hash), its message blobs (by hash), the attachments
// rendered into its messages, and the first prompt. The api-request entry that
// names the shape and the blobs of the request ends it; so does an answer, in
// transcripts that hold no such entry.
type startReader struct {
	done   bool
	shapes map[string][]Part // the system prompt and tools of each shape
	blobs  map[string]int    // the size of each message blob
}

// read records e if it describes the first request, and reports whether it was
// an api-request entry that did, which nothing else reads; one without its hash
// is left to add, which counts it as known and unused. The attachments and the
// prompt go on to add as well.
func (s *startReader) read(conv *Conversation, e entry, line []byte) bool {
	switch {
	case e.Type == "api-request-shape":
		var rec struct {
			ShapeHash string `json:"shapeHash"`
			Shape     struct {
				System json.RawMessage   `json:"system"`
				Tools  []json.RawMessage `json:"tools"`
			} `json:"shape"`
		}
		if json.Unmarshal(line, &rec) != nil || rec.ShapeHash == "" {
			return false
		}
		parts := []Part{{Kind: PartSystem, Chars: utf8.RuneCount(rec.Shape.System)}}
		for _, t := range rec.Shape.Tools {
			var tool struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(t, &tool)
			parts = append(parts, Part{Kind: PartTool, Name: tool.Name, Chars: utf8.RuneCount(t)})
		}
		s.shapes[rec.ShapeHash] = parts
		return true
	case e.Type == "api-request-blob":
		var rec struct {
			Hash    string          `json:"hash"`
			Message json.RawMessage `json:"message"`
		}
		if json.Unmarshal(line, &rec) != nil || rec.Hash == "" {
			return false
		}
		s.blobs[rec.Hash] = utf8.RuneCount(rec.Message)
		return true
	case e.Type == "api-request":
		var rec struct {
			ShapeHash string   `json:"shapeHash"`
			Tail      []string `json:"tail"`
		}
		if json.Unmarshal(line, &rec) != nil || rec.ShapeHash == "" {
			return false
		}
		s.done = true
		shape, ok := s.shapes[rec.ShapeHash]
		if !ok {
			return true
		}
		chars := 0
		for _, p := range shape {
			conv.Start.add(p.Kind, p.Name, p.Chars)
			chars += p.Chars
		}
		for _, h := range rec.Tail {
			n, ok := s.blobs[h]
			if !ok {
				return true // a message is missing: the request's size is unknown
			}
			chars += n
		}
		conv.Start.Chars = chars
		return true
	case e.IsSidechain:
	case e.Type == "user":
		conv.Start.add(PartPrompt, "", utf8.RuneCount(e.Message))
	case e.Type == "attachment":
		s.attachment(conv, line)
	}
	return false
}

// attachment records the part an attachment entry adds to the first request:
// what Claude Code rendered of it into the messages, which an attachment that
// is not sent lacks.
func (s *startReader) attachment(conv *Conversation, line []byte) {
	var rec struct {
		Rendered   json.RawMessage `json:"rendered"`
		Attachment struct {
			Type        string            `json:"type"`
			HookName    string            `json:"hookName"`
			AddedNames  []string          `json:"addedNames"`
			AddedBlocks []json.RawMessage `json:"addedBlocks"`
			Files       []struct {
				Type    string          `json:"type"`
				Content json.RawMessage `json:"content"`
			} `json:"files"`
		} `json:"attachment"`
	}
	if json.Unmarshal(line, &rec) != nil || len(rec.Rendered) == 0 {
		return
	}
	a, chars := rec.Attachment, utf8.RuneCount(rec.Rendered)
	switch {
	case a.HookName != "":
		conv.Start.add(PartHook, a.HookName, chars)
	case a.Type == "skill_listing":
		conv.Start.add(PartSkills, "", chars)
	case a.Type == "agent_listing_delta":
		conv.Start.add(PartAgents, "", chars)
	case a.Type == "deferred_tools_delta":
		conv.Start.add(PartDeferred, "", chars)
	case a.Type == "mcp_instructions_delta" && len(a.AddedNames) == len(a.AddedBlocks):
		// One block per server; the heading they share is left to the gap.
		for i, name := range a.AddedNames {
			conv.Start.add(PartMCP, name, utf8.RuneCount(a.AddedBlocks[i]))
		}
	case a.Type == "instructions":
		// The auto memory comes as files of its own among the instructions.
		memory := 0
		for _, f := range a.Files {
			if f.Type == "AutoMem" {
				memory += utf8.RuneCount(f.Content)
			}
		}
		conv.Start.add(PartMemory, "", min(memory, chars))
		conv.Start.add(PartInstructions, "", chars-min(memory, chars))
	default:
		conv.Start.add(PartOther, a.Type, chars)
	}
}

// add adds chars to the part of that kind and name, created if needed.
func (s *Start) add(kind, name string, chars int) {
	if chars == 0 {
		return
	}
	for i := range s.Parts {
		if s.Parts[i].Kind == kind && s.Parts[i].Name == name {
			s.Parts[i].Chars += chars
			return
		}
	}
	s.Parts = append(s.Parts, Part{Kind: kind, Name: name, Chars: chars})
}

// add folds one entry into the conversation and updates the coverage.
func (r *Reader) add(conv *Conversation, pending **Turn, lastMessageID *string, e entry) {
	ts, tsErr := time.Parse(time.RFC3339Nano, e.Timestamp)
	if conv.Cwd == "" {
		conv.Cwd = e.Cwd
	}
	if e.SessionID != "" && !e.IsSidechain && !slices.Contains(conv.Sessions, e.SessionID) {
		conv.Sessions = append(conv.Sessions, e.SessionID)
	}
	noteAdviceBody(conv, e)
	switch {
	case e.Type == "attachment" && isAdvice(e):
		if e.IsSidechain || e.UUID == "" || tsErr != nil || r.seen[e.UUID] {
			r.Coverage.Ignored++
			return
		}
		r.seen[e.UUID] = true
		r.Coverage.Interpreted++
		// The prompt hook's advice comes before the turn's first answer, which
		// adds the turn; the stop hook's comes after it, at the end of the turn.
		turn := len(conv.Turns)
		if e.Attachment.HookEvent == "Stop" && *pending == nil {
			turn = max(turn-1, 0)
		}
		conv.Advices = append(conv.Advices, Advice{UUID: e.UUID, Time: ts, Turn: turn, Request: len(conv.Requests),
			Handoff: proposedHandoff(attachmentText(e))})
	case e.Type == "system" && e.Subtype == "compact_boundary":
		if e.CompactMetadata == nil || e.UUID == "" || tsErr != nil {
			r.Coverage.Skipped++
			return
		}
		if r.seen[e.UUID] {
			r.Coverage.Ignored++
			return
		}
		r.seen[e.UUID] = true
		r.Coverage.Compactions++
		r.Coverage.Interpreted++
		*pending = nil
		// A compaction before any answer to the advice, as when the client
		// compacts on the advised prompt, makes it moot rather than missed.
		if n := len(conv.Advices); n > 0 && !conv.Advices[n-1].Rendered && !conv.Advices[n-1].replied {
			conv.Advices[n-1].Moot = true
		}
		conv.Compactions = append(conv.Compactions, Compaction{
			UUID: e.UUID, Time: ts, Trigger: e.CompactMetadata.Trigger, PreTokens: e.CompactMetadata.PreTokens,
			AfterTurns: len(conv.Turns), AfterRequests: len(conv.Requests), AfterBlocks: len(conv.Blocks),
		})
	case e.Type == "user" || e.Type == "assistant":
		if e.IsSidechain {
			r.Coverage.Ignored++
			return
		}
		var m message
		if tsErr != nil || json.Unmarshal(e.Message, &m) != nil || len(m.Content) == 0 {
			r.Coverage.Skipped++
			return
		}
		r.Coverage.Interpreted++
		cur := len(conv.Turns)
		if *pending == nil {
			cur--
		}
		block := Block{Turn: max(cur, 0), Bytes: len(m.Content), Request: len(conv.Requests)}
		if e.Type == "user" {
			hasResult, hasText, ok := userContent(m.Content)
			if !ok {
				r.Coverage.Interpreted--
				r.Coverage.Skipped++
				return
			}
			block.ToolResult = hasResult
			if hasResult && conv.Human == 1 && conv.Resume != nil && conv.Resume.Path == "" {
				conv.Resume.Path = pickedHandoff(m.Content)
			}
			if hasText && !hasResult && !e.IsMeta && !e.IsCompactSummary {
				*pending = &Turn{Time: ts, Block: len(conv.Blocks),
					Advisable: conv.Human > 0 && (r.Typed == nil || r.Typed(promptText(m.Content)))}
				if e.Origin != nil && e.Origin.Kind == "human" {
					(*pending).Human = true
					(*pending).Prompt = startOf(promptText(m.Content), promptRunes)
					if conv.Human == 0 {
						conv.Resume = resumeOf(m.Content, ts, len(conv.Turns), len(conv.Requests))
					}
					conv.Human++
				}
				block.Turn = len(conv.Turns)
			}
			conv.Blocks = append(conv.Blocks, block)
			return
		}
		conv.Blocks = append(conv.Blocks, block)
		conv.Writes = append(conv.Writes, handoffWrites(m.Content, ts)...)
		for _, call := range ToolCalls(m.Content) {
			// The same call copied into the next session's file counts once.
			if call.ID != "" && r.seen["tool:"+call.ID] {
				continue
			}
			r.seen["tool:"+call.ID] = call.ID != ""
			if conv.Calls == nil {
				conv.Calls = map[string]int{}
			}
			conv.Calls[call.Tool]++
		}
		// A synthetic message, such as "Prompt is too long", answers no advice.
		if m.Usage == nil || m.Usage.Input+m.Usage.CacheRead+m.Usage.CacheCreate > 0 {
			noteReply(conv, m.Content)
		}
		if m.Usage == nil || (m.ID != "" && m.ID == *lastMessageID) {
			return // a content block of a request already counted
		}
		prompt := m.Usage.Input + m.Usage.CacheRead + m.Usage.CacheCreate
		if prompt == 0 {
			return // synthetic message
		}
		*lastMessageID = m.ID
		if *pending != nil {
			(*pending).PromptTokens = prompt
			(*pending).Request = len(conv.Requests)
			conv.Turns = append(conv.Turns, **pending)
			*pending = nil
		}
		if len(conv.Turns) > 0 {
			conv.Requests = append(conv.Requests, Request{Time: ts, Turn: len(conv.Turns) - 1, PromptTokens: prompt, CacheRead: m.Usage.CacheRead})
		}
	case ignoredTypes[e.Type] || e.Type == "system":
		r.Coverage.Ignored++
	default:
		r.Coverage.Skipped++
	}
}

// isAdvice reports whether an attachment entry is an advice: the system
// message of the prompt hook, or the reason the stop hook blocked the end of a
// turn with. Both start with the advice's prefix; the stop hook's reminder of
// an advice already given does not, so it does not count twice.
func isAdvice(e entry) bool {
	a := e.Attachment
	switch {
	case a == nil:
		return false
	case a.Type == "hook_system_message" && a.HookEvent == "UserPromptSubmit":
		var content string
		return json.Unmarshal(a.Content, &content) == nil && strings.HasPrefix(content, advisor.MessagePrefix)
	case a.Type == "hook_additional_context" && a.HookEvent == "Stop":
		var content []string
		return json.Unmarshal(a.Content, &content) == nil && len(content) > 0 && strings.HasPrefix(content[0], advisor.MessagePrefix)
	// Before 0.5.0 the stop hook blocked with a decision, which older
	// transcripts still hold.
	case a.Type == "hook_blocking_error" && a.HookEvent == "Stop":
		return a.BlockingError != nil && strings.HasPrefix(a.BlockingError.BlockingError, advisor.MessagePrefix)
	}
	return false
}

// noteReply records what an assistant message did for the last advice: that
// text answered it, and that the advice reached the user. The advice asks for
// its section in the reply of the turn it lands in, but a prompt typed while
// the model answers is recorded as a turn of its own before the advice, so the
// reply carrying it belongs to the turn after the one the advice is numbered
// at. It is therefore counted for the last advice wherever it comes, until the
// next advice or a compaction, which makes it moot, replaces it: a reply
// further away belongs to another advice, not this one.
//
// The advice reached the user when the message holds its section, the path of
// the handoff it proposed, or a compact line. A model often writes the handoff
// first and then gives only the lines to copy: the stop hook takes those lines
// as the advice given, and so does the report.
func noteReply(conv *Conversation, raw json.RawMessage) {
	if len(conv.Advices) == 0 {
		return
	}
	a := &conv.Advices[len(conv.Advices)-1]
	if n := len(conv.Compactions); n > 0 && conv.Compactions[n-1].Time.After(a.Time) {
		return
	}
	// Only a message that may give the advice is decoded once text answered it.
	if a.Rendered || a.Moot || a.replied && !bytes.Contains(raw, []byte(advisor.SectionMark)) &&
		!bytes.Contains(raw, []byte(handoffDir)) && !bytes.Contains(raw, []byte(compactCommand)) {
		return
	}
	text := promptText(raw)
	if strings.TrimSpace(text) == "" {
		return
	}
	a.replied = true
	a.Rendered = advisor.HasSection(text) ||
		a.Handoff != "" && strings.Contains(text, handoffDir+a.Handoff+"-") ||
		hasCompactLine(text)
}

// handoffDir is how the advice names the handoff folder, at the end of its
// path, and compactCommand the command its compact line starts with.
const (
	handoffDir     = ".jalon/handoffs/"
	compactCommand = "/compact"
)

// proposedAt finds the handoff name prefix in the advice's instruction, which
// asks to write {dir}/{name}-<short-slug>.md.
var proposedAt = regexp.MustCompile(regexp.QuoteMeta(handoffDir) + `(\S+?)-<short-slug>\.md`)

// proposedHandoff is the handoff name prefix an advice's text proposes, "" when
// it names none.
func proposedHandoff(text string) string {
	if m := proposedAt.FindStringSubmatch(text); m != nil {
		return m[1]
	}
	return ""
}

// hasCompactLine reports whether text holds a line that gives the compact
// command, alone or with its focus, as the advice's compact option gives it:
// not /compaction or /compact_boundary.
func hasCompactLine(text string) bool {
	for line := range strings.Lines(text) {
		if f := strings.Fields(line); len(f) > 0 && f[0] == compactCommand {
			return true
		}
	}
	return false
}

// attachmentText is the text of a hook attachment: its content, a string or a
// list of strings, or the reason a stop hook blocked with.
func attachmentText(e entry) string {
	a := e.Attachment
	if a == nil {
		return ""
	}
	if a.BlockingError != nil {
		return a.BlockingError.BlockingError
	}
	var text string
	if json.Unmarshal(a.Content, &text) == nil {
		return text
	}
	var texts []string
	if json.Unmarshal(a.Content, &texts) == nil {
		return strings.Join(texts, "\n")
	}
	return ""
}

// noteAdviceBody reads the handoff the last advice proposed from the context
// the prompt hook added with it: its system message, the advice, holds only
// the size, and its instruction comes in the next attachment. The note on
// later prompts names a written handoff, not one to write, so it matches no
// proposal.
func noteAdviceBody(conv *Conversation, e entry) {
	if e.Type != "attachment" || e.IsSidechain || e.Attachment == nil || e.Attachment.Type != "hook_additional_context" ||
		e.Attachment.HookEvent != "UserPromptSubmit" || len(conv.Advices) == 0 {
		return
	}
	if a := &conv.Advices[len(conv.Advices)-1]; a.Handoff == "" && !a.replied {
		a.Handoff = proposedHandoff(attachmentText(e))
	}
}

// resumeOf is the resume a prompt holds, nil when it names no handoff file by
// an absolute path. The last path named wins.
func resumeOf(raw json.RawMessage, at time.Time, turn, request int) *Resume {
	var res *Resume
	text := promptText(raw)
	// The tags of a slash command glue its arguments to <command-args>.
	for _, m := range handoff.Mentions(commandTag.ReplaceAllString(text, " ")) {
		if p := m.Path(); p != "" {
			res = &Resume{Path: p, Time: at, Turn: turn, Request: request}
		}
	}
	if res == nil && strings.Contains(text, "<command-name>/jalon-resume</command-name>") {
		// No path: jalon handoffs picks the handoff and prints it, see pickedHandoff.
		res = &Resume{Time: at, Turn: turn, Request: request}
	}
	return res
}

// handoffsOutput is how jalon handoffs prints the handoff it picked.
var handoffsOutput = regexp.MustCompile(`(?m)^Folder: (/.+)\nHandoff: (.+\.md)$`)

// pickedHandoff is the path of the handoff that jalon handoffs printed in a
// tool result, "" when it printed none.
func pickedHandoff(raw json.RawMessage) string {
	var blocks []struct {
		Type    string          `json:"type"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	for _, b := range blocks {
		if b.Type != "tool_result" || len(b.Content) == 0 {
			continue
		}
		if m := handoffsOutput.FindStringSubmatch(promptText(b.Content)); m != nil {
			if p := filepath.Join(m[1], m[2]); handoff.IsPath(p) {
				return p
			}
		}
	}
	return ""
}

// promptText is the text of a prompt's content: a string, or its text blocks,
// "" when it is neither.
func promptText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) != nil {
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(raw, &blocks) != nil {
			return ""
		}
		for _, b := range blocks {
			if b.Type == "text" {
				text += b.Text + "\n"
			}
		}
	}
	return text
}

var (
	// ideContext is what an IDE adds to a prompt: the file opened, the selection.
	ideContext = regexp.MustCompile(`(?s)<ide_\w+>.*?</ide_\w+>`)
	pasted     = regexp.MustCompile(`(?s)<pasted_content[^>]*>.*?</pasted_content[^>]*>`)
	// A slash command is recorded as its message, name and arguments in tags.
	commandMessage = regexp.MustCompile(`(?s)<command-message>.*?</command-message>`)
	commandTag     = regexp.MustCompile(`</?command-(name|args)>`)
)

// startOf is the first n runes of s without what an IDE added, with pasted
// text marked, a slash command as typed, and its spaces and line breaks
// collapsed, with … when it is cut.
func startOf(s string, n int) string {
	s = pasted.ReplaceAllString(ideContext.ReplaceAllString(s, ""), "[pasted]")
	s = commandTag.ReplaceAllString(commandMessage.ReplaceAllString(s, ""), " ")
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}

// handoffWrites are the Write tool uses on a handoff file in the content of an
// assistant message.
func handoffWrites(raw json.RawMessage, at time.Time) []Write {
	if !bytes.Contains(raw, []byte(`"Write"`)) {
		return nil
	}
	var blocks []struct {
		Type  string `json:"type"`
		Name  string `json:"name"`
		Input struct {
			FilePath string `json:"file_path"`
		} `json:"input"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	var out []Write
	for _, b := range blocks {
		if b.Type == "tool_use" && b.Name == "Write" && handoff.IsPath(b.Input.FilePath) {
			out = append(out, Write{Path: b.Input.FilePath, Time: at})
		}
	}
	return out
}

// Output is one tool result of the conversation: the tool that produced it,
// what it acted on, and how big the result is in bytes. Tool and Target are ""
// until the tool_use the result answers has been read, and stay "" when it was
// not: a tool is never guessed from the result alone.
type Output struct {
	Tool   string
	Target string
	Bytes  int
	// ID is the tool_use_id of the call the result answers.
	ID string
}

// targetRunes bounds the target kept of a tool call: it goes into the
// instruction sent to the model, so a command or a path never carries a line
// break or a page of text with it.
const targetRunes = 80

// ToolResults are the tool_result blocks of a user message, each sized by its
// own content: calls made in parallel arrive as several blocks of one entry,
// whose own length is their sum.
func ToolResults(raw json.RawMessage) []Output {
	if !bytes.Contains(raw, []byte(`"tool_result"`)) {
		return nil
	}
	var blocks []struct {
		Type      string          `json:"type"`
		ToolUseID string          `json:"tool_use_id"`
		Content   json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	var out []Output
	for _, b := range blocks {
		if b.Type == "tool_result" {
			out = append(out, Output{Bytes: len(b.Content), ID: b.ToolUseID})
		}
	}
	return out
}

// ToolCalls are the tool_use blocks of an assistant message: the id the result
// will answer, the tool's name, server-qualified as the client writes it for an
// MCP tool, and the target it acts on, "" when its input names none.
func ToolCalls(raw json.RawMessage) []Output {
	if !bytes.Contains(raw, []byte(`"tool_use"`)) {
		return nil
	}
	var blocks []struct {
		Type  string `json:"type"`
		ID    string `json:"id"`
		Name  string `json:"name"`
		Input struct {
			FilePath string `json:"file_path"`
			Command  string `json:"command"`
			Pattern  string `json:"pattern"`
		} `json:"input"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	var out []Output
	for _, b := range blocks {
		if b.Type != "tool_use" {
			continue
		}
		target := cmp.Or(b.Input.FilePath, b.Input.Command, b.Input.Pattern)
		out = append(out, Output{Tool: b.Name, Target: startOf(target, targetRunes), ID: b.ID})
	}
	return out
}

// userContent looks at the content of a user message: a string, or blocks.
// ok is false when it is neither.
func userContent(raw json.RawMessage) (hasResult, hasText, ok bool) {
	switch raw[0] {
	case '"':
		return false, true, true
	case '[':
		var blocks []struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(raw, &blocks) != nil {
			return false, false, false
		}
		for _, b := range blocks {
			switch b.Type {
			case "tool_result":
				hasResult = true
			case "text":
				hasText = true
			}
		}
		return hasResult, hasText, true
	}
	return false, false, false
}
