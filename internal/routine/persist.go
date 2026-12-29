// persist.go implements P3-1 routine persistence (重启不丢) and multi-replica
// leader election (只有 leader 执行 tick，杜绝重复触发)。
package routine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Persistence stores the routine registry across restarts.
type Persistence interface {
	Save([]Routine) error
	Load() ([]Routine, error)
}

// ---------- 文件持久化 ----------

// FileStore keeps routines as a single JSON snapshot (atomic write via tmp+rename).
type FileStore struct {
	path string
	mu   sync.Mutex
}

func NewFileStore(path string) *FileStore { return &FileStore{path: path} }

func (s *FileStore) Save(rs []Routine) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := json.MarshalIndent(rs, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path) // 原子替换，进程崩溃不留半截文件
}

func (s *FileStore) Load() ([]Routine, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil // 首次启动
		}
		return nil, err
	}
	var rs []Routine
	if err := json.Unmarshal(b, &rs); err != nil {
		return nil, fmt.Errorf("corrupt routine store %s: %w", s.path, err)
	}
	return rs, nil
}

// ---------- Scheduler 集成 ----------

// AttachPersistence enables save-on-mutation (Add / every outcome book).
func (s *Scheduler) AttachPersistence(p Persistence) {
	s.mu.Lock()
	s.persist = p
	s.mu.Unlock()
}

// LoadAll restores routines from persistence, keeping NextRunAt/LastRunAt/
// failure counters. 重启后已过期的 NextRunAt 会在下一 tick 立即补跑一次
// （错过窗口的补偿语义）；ID 冲突以持久化数据为准。
func (s *Scheduler) LoadAll(rs []Routine) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range rs {
		if r.ID == "" {
			r.ID = fmt.Sprintf("rt-%d", len(s.routines)+1)
		}
		if r.NextRunAt.IsZero() {
			r.NextRunAt = s.now().Add(r.Interval)
		}
		stored := r
		s.routines[stored.ID] = &stored
	}
	return nil
}

// snapshot 返回当前注册表副本（供持久化线程外调用）。
func (s *Scheduler) snapshot() []Routine {
	return s.List()
}

func (s *Scheduler) savePersist() {
	s.mu.Lock()
	p := s.persist
	s.mu.Unlock()
	if p == nil {
		return
	}
	_ = p.Save(s.snapshot())
}

// savePersistLocked 在持有 s.mu 时调用（Add 路径）：锁内同步落盘
// （快照极小，I/O 开销可忽略；同步保证返回时已持久化）。
func (s *Scheduler) savePersistLocked() {
	if s.persist == nil {
		return
	}
	out := make([]Routine, 0, len(s.routines))
	for _, r := range s.routines {
		out = append(out, *r)
	}
	_ = s.persist.Save(out)
}

// ---------- 多副本选主 ----------

// LeaderElector decides whether this replica may run the current tick.
// 实现必须幂等可重入（leader 每 tick 续约），且 TTL 过期后允许接管。
type LeaderElector interface {
	TryAcquire(ctx context.Context) bool
}

// LockStore is the minimal distributed-lock surface for leader election
// (satisfied by lease.InMemoryStore / lease.RedisStore).
type LockStore interface {
	Acquire(ctx context.Context, key, holder string, ttl time.Duration) error
}

// LeaseElector 用分布式锁实现选主：key 固定 "lease:scheduler"，
// TTL 默认 30s（> tick 间隔 15s，容忍一次 tick 抖动），leader 每 tick 重入续约。
type LeaseElector struct {
	Store  LockStore
	Holder string // 副本唯一 ID
	TTL    time.Duration
}

func NewLeaseElector(st LockStore, holder string, ttl time.Duration) *LeaseElector {
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	return &LeaseElector{Store: st, Holder: holder, TTL: ttl}
}

func (l *LeaseElector) TryAcquire(ctx context.Context) bool {
	err := l.Store.Acquire(ctx, "lease:scheduler", l.Holder, l.TTL)
	return err == nil // ErrBusy（他副本持锁）→ false
}

// SetLeaderElector installs the elector used by Start.
func (s *Scheduler) SetLeaderElector(e LeaderElector) {
	s.mu.Lock()
	s.leader = e
	s.mu.Unlock()
}
