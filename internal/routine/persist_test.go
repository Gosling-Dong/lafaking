package routine

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Gosling-Dong/lafaking/internal/lease"
)

// ---------- FileStore ----------

func TestFileStoreRoundtrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "routines.json")
	st := NewFileStore(path)
	// 首次读取：不存在 → 空
	rs, err := st.Load()
	if err != nil || len(rs) != 0 {
		t.Fatalf("first load: %v %d", err, len(rs))
	}
	want := []Routine{
		{ID: "rt-1", BotID: "demo", Prompt: "p", Interval: time.Hour,
			NextRunAt: time.Date(2026, 12, 30, 7, 0, 0, 0, time.UTC), ConsecutiveFailures: 2},
		{ID: "rt-2", BotID: "auto", Prompt: "q", Interval: 30 * time.Minute},
	}
	if err := st.Save(want); err != nil {
		t.Fatal(err)
	}
	got, err := st.Load()
	if err != nil || len(got) != 2 {
		t.Fatalf("load: %v %d", err, len(got))
	}
	if got[0].ID != "rt-1" || got[0].ConsecutiveFailures != 2 || !got[0].NextRunAt.Equal(want[0].NextRunAt) {
		t.Fatalf("roundtrip mismatch: %+v", got[0])
	}
}

// ---------- Scheduler 持久化 ----------

func TestSchedulerPersistenceAddAndLoadAll(t *testing.T) {
	path := filepath.Join(t.TempDir(), "routines.json")
	st := NewFileStore(path)
	s := NewScheduler(nil, nil)
	s.AttachPersistence(st)

	added, err := s.Add(baseRoutine())
	if err != nil {
		t.Fatal(err)
	}
	// Add 异步落盘，稍等写入
	deadline := time.Now().Add(2 * time.Second)
	for {
		rs, _ := st.Load()
		if len(rs) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("persistence not written after Add")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// 新调度器从持久化恢复，NextRunAt 保留
	s2 := NewScheduler(nil, nil)
	loaded, err := st.Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := s2.LoadAll(loaded); err != nil {
		t.Fatal(err)
	}
	got, ok := s2.Get(added.ID)
	if !ok {
		t.Fatal("restored routine missing")
	}
	if !got.NextRunAt.Equal(added.NextRunAt) {
		t.Fatalf("NextRunAt not preserved: %v vs %v", got.NextRunAt, added.NextRunAt)
	}
	// 恢复后仍可正常调度触发
	var runs atomic.Int64
	s2.exec = func(context.Context, Routine) error { runs.Add(1); return nil }
	clock := newClock(got.NextRunAt)
	s2.now = clock.Now
	if n := s2.Tick(context.Background()); n != 1 || runs.Load() != 1 {
		t.Fatalf("restored tick: n=%d runs=%d", n, runs.Load())
	}
}

func TestSchedulerPersistenceAfterTick(t *testing.T) {
	path := filepath.Join(t.TempDir(), "routines.json")
	st := NewFileStore(path)
	clock := newClock(time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC))
	s := NewScheduler(func(context.Context, Routine) error { return nil }, clock.Now)
	s.AttachPersistence(st)
	s.Add(baseRoutine())

	clock.Set(time.Date(2026, 12, 29, 9, 10, 0, 0, time.UTC))
	s.Tick(context.Background()) // 触发一次 → book → 落盘

	rs, err := st.Load()
	if err != nil || len(rs) != 1 {
		t.Fatalf("load: %v %d", err, len(rs))
	}
	if rs[0].LastStatus != StatusOK || rs[0].ConsecutiveFailures != 0 {
		t.Fatalf("persisted state: %+v", rs[0])
	}
	if rs[0].LastRunAt.IsZero() {
		t.Fatal("LastRunAt not persisted")
	}
}

// ---------- 选主 ----------

type staticElector struct{ allow bool }

func (e staticElector) TryAcquire(context.Context) bool { return e.allow }

func TestLeaderBlocksTick(t *testing.T) {
	clock := newClock(time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC))
	var runs atomic.Int64
	s := NewScheduler(func(context.Context, Routine) error { runs.Add(1); return nil }, clock.Now)
	s.Add(baseRoutine())
	s.SetLeaderElector(staticElector{allow: false})

	clock.Set(time.Date(2026, 12, 29, 9, 10, 0, 0, time.UTC))
	s.Tick(context.Background()) // 直接 Tick 不走 elector（Start 才走）——验证 Start 语义用下面的手动循环
	// Start 循环验证：手动模拟 isLeader 判定
	if s.isLeader(context.Background()) {
		t.Fatal("non-leader must not be elected")
	}

	s2 := NewScheduler(func(context.Context, Routine) error { runs.Add(10); return nil }, clock.Now)
	s2.Add(baseRoutine())
	s2.SetLeaderElector(staticElector{allow: true})
	if !s2.isLeader(context.Background()) {
		t.Fatal("leader must be elected")
	}
}

func TestLeaseElectorSingleWinner(t *testing.T) {
	st := lease.NewInMemoryStore()
	e1 := NewLeaseElector(st, "replica-1", time.Minute)
	e2 := NewLeaseElector(st, "replica-2", time.Minute)
	ctx := context.Background()
	if !e1.TryAcquire(ctx) {
		t.Fatal("e1 must win first")
	}
	if e2.TryAcquire(ctx) {
		t.Fatal("e2 must be blocked while e1 holds")
	}
	// e1 重入续约成功
	if !e1.TryAcquire(ctx) {
		t.Fatal("e1 re-entrant renew failed")
	}
}

// fakeLockStore：可拨动时钟的锁实现（验证 TTL 过期接管，不 sleep 真实时间）。
type fakeLockStore struct {
	mu      sync.Mutex
	holder  string
	expires time.Time
	now     func() time.Time
}

func (f *fakeLockStore) Acquire(_ context.Context, _ string, holder string, ttl time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	if f.holder != "" && f.holder != holder && now.Before(f.expires) {
		return lease.ErrBusy
	}
	f.holder = holder
	f.expires = now.Add(ttl)
	return nil
}

func TestLeaseElectorTakeoverAfterTTL(t *testing.T) {
	base := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	cur := atomic.Int64{}
	cur.Store(base.UnixNano())
	st := &fakeLockStore{now: func() time.Time { return time.Unix(0, cur.Load()).UTC() }}
	e1 := NewLeaseElector(st, "replica-1", 30*time.Second)
	e2 := NewLeaseElector(st, "replica-2", 30*time.Second)
	ctx := context.Background()
	if !e1.TryAcquire(ctx) || e2.TryAcquire(ctx) {
		t.Fatal("initial election wrong")
	}
	// e1 每 tick 重入续约（leader 活着）：2 个 tick 后仍持锁
	cur.Store(base.Add(15 * time.Second).UnixNano())
	if !e1.TryAcquire(ctx) {
		t.Fatal("leader renew failed")
	}
	cur.Store(base.Add(30 * time.Second).UnixNano())
	if e2.TryAcquire(ctx) {
		t.Fatal("e2 must be blocked while e1 renews")
	}
	// e1 失联（不再续约）→ TTL 过期 → e2 接管
	cur.Store(base.Add(61 * time.Second).UnixNano())
	if !e2.TryAcquire(ctx) {
		t.Fatal("e2 must take over after TTL")
	}
}

func TestStartRespectsElector(t *testing.T) {
	clock := newClock(time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC))
	var runs atomic.Int64
	s := NewScheduler(func(context.Context, Routine) error { runs.Add(1); return nil }, clock.Now)
	s.Add(baseRoutine())
	// elector 拒绝 → Start 循环永不触发
	flip := atomic.Bool{}
	flip.Store(false)
	s.SetLeaderElector(electorFunc(func(context.Context) bool { return flip.Load() }))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Start(ctx, 20*time.Millisecond)
	// 非 leader 期间跑 150ms，不应有触发
	time.Sleep(150 * time.Millisecond)
	if got := runs.Load(); got != 0 {
		t.Fatalf("non-leader executed %d times", got)
	}
	// 切换为 leader 且拨到窗口 → 触发（NextRunAt=09:10）
	flip.Store(true)
	clock.Set(time.Date(2026, 12, 29, 9, 10, 0, 0, time.UTC))
	deadline := time.Now().Add(2 * time.Second)
	for runs.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("leader never executed")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

type electorFunc func(context.Context) bool

func (f electorFunc) TryAcquire(ctx context.Context) bool { return f(ctx) }

// ---------- 管理操作（Update/Pause/Resume/Delete） ----------

func TestUpdatePartialFields(t *testing.T) {
	clock := newClock(time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC))
	s := NewScheduler(nil, clock.Now)
	added, _ := s.Add(baseRoutine()) // interval 10m

	newName := "改名巡检"
	newIv := time.Hour
	n := 5
	updated, err := s.Update(added.ID, UpdateInput{
		Name: &newName, Interval: &newIv, MaxRetries: &n,
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != "改名巡检" || updated.Interval != time.Hour || updated.MaxRetries != 5 {
		t.Fatalf("updated: %+v", updated)
	}
	// interval 变更 → NextRunAt 重新对齐 now+1h
	if !updated.NextRunAt.Equal(clock.Now().Add(time.Hour)) {
		t.Fatalf("NextRunAt realigned: %v", updated.NextRunAt)
	}
	// 未指定字段保持
	if updated.Prompt != "巡检节点状态" {
		t.Fatalf("prompt changed unexpectedly: %q", updated.Prompt)
	}
}

func TestUpdateValidation(t *testing.T) {
	s := NewScheduler(nil, nil)
	added, _ := s.Add(baseRoutine())
	bad := time.Duration(-1)
	if _, err := s.Update(added.ID, UpdateInput{Interval: &bad}); err != ErrInvalidInterval {
		t.Fatalf("want ErrInvalidInterval, got %v", err)
	}
	if _, err := s.Update("rt-none", UpdateInput{}); err != ErrNotFound {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestPauseSkipsAndResumeRealigns(t *testing.T) {
	base := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	clock := newClock(base)
	var runs atomic.Int64
	s := NewScheduler(func(context.Context, Routine) error { runs.Add(1); return nil }, clock.Now)
	added, _ := s.Add(baseRoutine())

	if _, err := s.Pause(added.ID); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(added.ID)
	if !got.Paused {
		t.Fatal("not paused")
	}
	clock.Set(base.Add(10 * time.Minute)) // 窗口到，但 paused
	if n := s.Tick(context.Background()); n != 0 {
		t.Fatalf("paused routine fired %d", n)
	}
	// Resume → 从现在重新计时
	clock.Set(base.Add(11 * time.Minute))
	resumed, err := s.Resume(added.ID)
	if err != nil {
		t.Fatal(err)
	}
	if resumed.Paused || resumed.ConsecutiveFailures != 0 {
		t.Fatalf("resumed: %+v", resumed)
	}
	clock.Set(base.Add(11 * time.Minute).Add(10 * time.Minute))
	if n := s.Tick(context.Background()); n != 1 {
		t.Fatalf("resumed tick fired %d", n)
	}
}

func TestDeleteRemovesAndStopsScheduling(t *testing.T) {
	base := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	clock := newClock(base)
	var runs atomic.Int64
	s := NewScheduler(func(context.Context, Routine) error { runs.Add(1); return nil }, clock.Now)
	added, _ := s.Add(baseRoutine())
	if err := s.Delete(added.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(added.ID); err != ErrNotFound {
		t.Fatalf("double delete: %v", err)
	}
	clock.Set(base.Add(10 * time.Minute))
	if n := s.Tick(context.Background()); n != 0 {
		t.Fatalf("deleted routine fired %d", n)
	}
	if len(s.List()) != 0 {
		t.Fatal("list not empty")
	}
}

func TestManageOpsPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "routines.json")
	st := NewFileStore(path)
	s := NewScheduler(nil, nil)
	s.AttachPersistence(st)
	added, _ := s.Add(baseRoutine())

	_, _ = s.Pause(added.ID)
	rs, _ := st.Load()
	if !rs[0].Paused {
		t.Fatal("paused not persisted")
	}
	_, _ = s.Resume(added.ID)
	_ = s.Delete(added.ID)
	rs, _ = st.Load()
	if len(rs) != 0 {
		t.Fatalf("delete not persisted: %d", len(rs))
	}
}
