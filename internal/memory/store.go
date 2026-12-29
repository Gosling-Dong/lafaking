// Package memory implements per-agent Markdown long-term memory with
// optimistic locking, versioned snapshots and an audit trail.
//
// Layout: <root>/agents/<botID>/memory/memory.md        (current)
//
//	<root>/agents/<botID>/memory/versions/v<N>.md
//	<root>/agents/<botID>/memory/audit.log
package memory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	ErrConflict     = errors.New("memory version conflict: re-read and re-apply")
	ErrNotFound     = errors.New("memory file not found")
	ErrBotIsolation = errors.New("path escapes agent memory namespace")
)

type Entry struct {
	BotID   string `json:"botId"`
	Content string `json:"content"`
	Version int64  `json:"version"`
}

type AuditLine struct {
	At       time.Time `json:"at"`
	Actor    string    `json:"actor"`
	Action   string    `json:"action"` // read | write | human_edit | conflict
	Version  int64     `json:"version"`
	Expected int64     `json:"expectedVersion,omitempty"`
	Bytes    int       `json:"bytes"`
}

type Store struct {
	root string
	mu   sync.Mutex // serializes writers; readers use OS files
	now  func() time.Time
}

func NewStore(root string) *Store {
	return &Store{root: root, now: time.Now}
}

func (s *Store) dir(botID string) (string, error) {
	// Strict namespace: alphanumeric + dash/underscore only, 1-64 chars.
	if len(botID) == 0 || len(botID) > 64 {
		return "", ErrBotIsolation
	}
	for _, r := range botID {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return "", ErrBotIsolation
		}
	}
	return filepath.Join(s.root, "agents", botID, "memory"), nil
}

// Read returns current content and version; empty store = version 0.
func (s *Store) Read(botID string) (Entry, error) {
	dir, err := s.dir(botID)
	if err != nil {
		return Entry{}, err
	}
	raw, err := os.ReadFile(filepath.Join(dir, "memory.md"))
	if errors.Is(err, os.ErrNotExist) {
		return Entry{BotID: botID, Version: 0}, nil
	}
	if err != nil {
		return Entry{}, err
	}
	meta := s.readVersion(dir)
	s.audit(dir, AuditLine{Actor: "agent", Action: "read", Version: meta, Bytes: len(raw)})
	return Entry{BotID: botID, Content: string(raw), Version: meta}, nil
}

// Write applies an agent/human edit. expectedVersion must match current
// (optimistic lock); 0 creates the memory file. Conflicts return ErrConflict.
func (s *Store) Write(botID, content, actor string, expectedVersion int64) (Entry, error) {
	dir, err := s.dir(botID)
	if err != nil {
		return Entry{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := int64(0)
	if raw, err := os.ReadFile(filepath.Join(dir, "memory.md")); err == nil {
		cur = s.readVersion(dir)
		_ = raw
	} else if !errors.Is(err, os.ErrNotExist) {
		return Entry{}, err
	}
	if cur != expectedVersion {
		s.audit(dir, AuditLine{Actor: actor, Action: "conflict", Version: cur, Expected: expectedVersion, Bytes: len(content)})
		return Entry{BotID: botID, Version: cur}, ErrConflict
	}
	if err := os.MkdirAll(filepath.Join(dir, "versions"), 0o755); err != nil {
		return Entry{}, err
	}
	next := cur + 1
	if cur > 0 {
		prev, _ := os.ReadFile(filepath.Join(dir, "memory.md"))
		if err := os.WriteFile(filepath.Join(dir, "versions", "v"+strconv.FormatInt(cur, 10)+".md"), prev, 0o644); err != nil {
			return Entry{}, err
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "memory.md"), []byte(content), 0o644); err != nil {
		return Entry{}, err
	}
	if err := os.WriteFile(filepath.Join(dir, "version"), []byte(strconv.FormatInt(next, 10)), 0o644); err != nil {
		return Entry{}, err
	}
	action := "write"
	if actor == "human" {
		action = "human_edit"
	}
	s.audit(dir, AuditLine{Actor: actor, Action: action, Version: next, Expected: expectedVersion, Bytes: len(content)})
	return Entry{BotID: botID, Content: content, Version: next}, nil
}

// Versions lists archived snapshot versions (ascending).
func (s *Store) Versions(botID string) ([]int64, error) {
	dir, err := s.dir(botID)
	if err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(filepath.Join(dir, "versions"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []int64
	for _, e := range ents {
		if v, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(e.Name(), "v"), ".md"), 10, 64); err == nil {
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}

func (s *Store) readVersion(dir string) int64 {
	raw, err := os.ReadFile(filepath.Join(dir, "version"))
	if err != nil {
		return 0
	}
	v, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		return 0
	}
	return v
}

func (s *Store) audit(dir string, l AuditLine) {
	l.At = s.now()
	f, err := os.OpenFile(filepath.Join(dir, "audit.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s actor=%s action=%s version=%d expected=%d bytes=%d\n",
		l.At.UTC().Format(time.RFC3339), l.Actor, l.Action, l.Version, l.Expected, l.Bytes)
}
