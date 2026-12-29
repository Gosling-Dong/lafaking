// Package lease implements per-bot exclusive execution leases (本地节点 ⇄
// 云端沙箱交棒的互斥底座，ARCHITECTURE.md §2)。同一 bot 同时只允许一个执行位；
// 抢占需先显式 revoke 旧 holder，杜绝工作区双写。
package lease

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/Gosling-Dong/lafaking/internal/sandbox"
)

var (
	ErrBusy     = errors.New("bot busy: held by another executor")
	ErrNotOwner = errors.New("lease not owned by caller")
)

// Store is the lease backend (in-memory for dev/tests; Redis for prod).
type Store interface {
	// Acquire tries to take the lease; returns ErrBusy with the current holder on conflict.
	Acquire(ctx context.Context, key, holder string, ttl time.Duration) error
	// Renew extends the lease if (and only if) holder owns it.
	Renew(ctx context.Context, key, holder string, ttl time.Duration) error
	// Release drops the lease if owned by holder; otherwise ErrNotOwner.
	Release(ctx context.Context, key, holder string) error
	// Holder returns the current holder ("" when free).
	Holder(ctx context.Context, key string) (string, error)
}

// ---------- in-memory ----------

type memEntry struct {
	holder  string
	expires time.Time
}

type InMemoryStore struct {
	mu  sync.Mutex
	m   map[string]memEntry
	now func() time.Time
}

func NewInMemoryStore() *InMemoryStore {
	return &InMemoryStore{m: map[string]memEntry{}, now: time.Now}
}

func (s *InMemoryStore) Acquire(_ context.Context, key, holder string, ttl time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.m[key]; ok && s.now().Before(e.expires) {
		if e.holder != holder {
			return ErrBusy
		}
		s.m[key] = memEntry{holder: holder, expires: s.now().Add(ttl)} // re-entrant renew
		return nil
	}
	s.m[key] = memEntry{holder: holder, expires: s.now().Add(ttl)}
	return nil
}

func (s *InMemoryStore) Renew(_ context.Context, key, holder string, ttl time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.m[key]
	if !ok || e.holder != holder || !s.now().Before(e.expires) {
		return ErrNotOwner
	}
	s.m[key] = memEntry{holder: holder, expires: s.now().Add(ttl)}
	return nil
}

func (s *InMemoryStore) Release(_ context.Context, key, holder string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.m[key]
	if !ok || e.holder != holder {
		return ErrNotOwner
	}
	delete(s.m, key)
	return nil
}

func (s *InMemoryStore) Holder(_ context.Context, key string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.m[key]
	if !ok || !s.now().Before(e.expires) {
		return "", nil
	}
	return e.holder, nil
}

// Manager binds lease keys to bots and drives acquire/renew/release around runs.
type Manager struct {
	Store Store
	TTL   time.Duration
}

func NewManager(st Store, ttl time.Duration) *Manager {
	if ttl <= 0 {
		ttl = 11 * time.Minute // 默认 > run 墙钟上限 10min
	}
	return &Manager{Store: st, TTL: ttl}
}

func (m *Manager) key(botID string) string { return "lease:bot:" + botID }

// AcquireForRun takes the bot's execution lease; holder = "run:<runID>".
func (m *Manager) AcquireForRun(ctx context.Context, botID, runID string) error {
	return m.Store.Acquire(ctx, m.key(botID), "run:"+runID, m.TTL)
}

// ReleaseAfterRun frees the lease.
func (m *Manager) ReleaseAfterRun(ctx context.Context, botID, runID string) error {
	return m.Store.Release(ctx, m.key(botID), "run:"+runID)
}

// BusyHolder reports who holds the bot (for API surface / diagnostics).
func (m *Manager) BusyHolder(ctx context.Context, botID string) (string, error) {
	return m.Store.Holder(ctx, m.key(botID))
}

// HandoffSnapshot ports workspace state from an old computer to a fresh one
// (sandbox⇄sandbox 交棒)。节点⇄沙箱的文件级快照需上游 listFiles 能力，
// 当前节点侧以租约互斥保证不双写（见 docs/ACCEPTANCE-REPORT.md §4）。
func HandoffSnapshot(ctx context.Context, p sandbox.SandboxProvider, from, to sandbox.ComputerRef) error {
	actx := sandbox.AdapterContext{OperationID: "handoff-" + from.ID, TraceID: to.ID, BotID: from.BotID, Ctx: ctx}
	files, err := p.ExportWorkspace(from, actx)
	if err != nil {
		return nil // stopped/destroyed source: nothing to carry over
	}
	if len(files) == 0 {
		return nil
	}
	return p.ImportWorkspace(to, files, actx)
}
