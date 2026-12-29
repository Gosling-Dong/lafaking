package routine

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func baseRoutine() Routine {
	return Routine{
		SpaceID: "sp-1", BotID: "demo", Name: "每日巡检",
		Prompt: "巡检节点状态", Interval: 10 * time.Minute,
		MaxRetries: 2, Backoff: time.Minute,
	}
}

// mutableClock 支持测试中显式拨动时间。
type mutableClock struct {
	cur atomic.Int64
}

func newClock(base time.Time) *mutableClock {
	c := &mutableClock{}
	c.cur.Store(base.UnixNano())
	return c
}

func (c *mutableClock) Now() time.Time  { return time.Unix(0, c.cur.Load()).UTC() }
func (c *mutableClock) Set(t time.Time) { c.cur.Store(t.UnixNano()) }

func TestIntervalFiresOncePerWindow(t *testing.T) {
	base := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	clock := newClock(base)
	var runs atomic.Int64
	s := NewScheduler(func(context.Context, Routine) error {
		runs.Add(1)
		return nil
	}, clock.Now)
	r, err := s.Add(baseRoutine())
	if err != nil {
		t.Fatal(err)
	}

	// 窗口未到：不触发
	if n := s.Tick(context.Background()); n != 0 {
		t.Fatalf("pre-window tick fired %d", n)
	}
	if got := runs.Load(); got != 0 {
		t.Fatalf("pre-window runs=%d", got)
	}

	// 窗口到达：触发一次
	clock.Set(base.Add(10 * time.Minute))
	if n := s.Tick(context.Background()); n != 1 {
		t.Fatalf("due tick fired %d", n)
	}
	// 幂等：同窗口重复 tick 不再触发
	if n := s.Tick(context.Background()); n != 0 {
		t.Fatalf("same-window tick fired %d", n)
	}
	if got := runs.Load(); got != 1 {
		t.Fatalf("runs after idempotent ticks=%d", got)
	}
	// 下一个窗口再触发
	clock.Set(base.Add(20 * time.Minute))
	if n := s.Tick(context.Background()); n != 1 {
		t.Fatalf("second window tick fired %d", n)
	}
	if got := runs.Load(); got != 2 {
		t.Fatalf("runs=%d", got)
	}
	got, _ := s.Get(r.ID)
	if got.LastStatus != StatusOK || got.ConsecutiveFailures != 0 {
		t.Fatalf("status=%s fails=%d", got.LastStatus, got.ConsecutiveFailures)
	}
}

func TestRetryThenFailure(t *testing.T) {
	base := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	clock := newClock(base)
	var attempts atomic.Int64
	s := NewScheduler(func(context.Context, Routine) error {
		attempts.Add(1)
		return errors.New("boom")
	}, clock.Now)
	s.Add(baseRoutine()) // MaxRetries=2, Backoff=1m

	due := base.Add(10 * time.Minute)
	// 首次失败 → retry-scheduled, backoff 1m
	clock.Set(due)
	s.Tick(context.Background())
	rs := s.List()
	if rs[0].LastStatus != StatusRetry || !rs[0].NextRunAt.Equal(due.Add(time.Minute)) {
		t.Fatalf("after 1st fail: status=%s next=%v", rs[0].LastStatus, rs[0].NextRunAt)
	}
	// 重试 1 失败 → backoff 2m（指数）
	clock.Set(due.Add(time.Minute))
	s.Tick(context.Background())
	rs = s.List()
	if !rs[0].NextRunAt.Equal(due.Add(3 * time.Minute)) {
		t.Fatalf("after 2nd fail: next=%v want %v", rs[0].NextRunAt, due.Add(3*time.Minute))
	}
	// 重试 2 失败 → MaxRetries 耗尽 → failed, 回到正常 interval
	clock.Set(due.Add(3 * time.Minute))
	s.Tick(context.Background())
	rs = s.List()
	if rs[0].LastStatus != StatusFailed {
		t.Fatalf("want failed, got %s", rs[0].LastStatus)
	}
	if !rs[0].NextRunAt.Equal(due.Add(13 * time.Minute)) {
		t.Fatalf("after exhausted: next=%v", rs[0].NextRunAt)
	}
	if got := attempts.Load(); got != 3 { // 1 + 2 retries
		t.Fatalf("attempts=%d want 3", got)
	}
	// 重试耗尽后计数复位，下一窗口重新开始
	if rs[0].ConsecutiveFailures != 0 {
		t.Fatalf("failures not reset: %d", rs[0].ConsecutiveFailures)
	}
}

func TestRetryRecoversOnSuccess(t *testing.T) {
	base := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	clock := newClock(base)
	var fail atomic.Bool
	fail.Store(true)
	s := NewScheduler(func(context.Context, Routine) error {
		if fail.Load() {
			return errors.New("flaky")
		}
		return nil
	}, clock.Now)
	s.Add(baseRoutine())

	clock.Set(base.Add(10 * time.Minute))
	s.Tick(context.Background())
	fail.Store(false)
	clock.Set(base.Add(11 * time.Minute))
	s.Tick(context.Background())
	rs := s.List()
	if rs[0].LastStatus != StatusOK || rs[0].ConsecutiveFailures != 0 {
		t.Fatalf("recover: status=%s fails=%d", rs[0].LastStatus, rs[0].ConsecutiveFailures)
	}
}

func TestQuietHoursSkipsAndReschedules(t *testing.T) {
	base := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	clock := newClock(base)
	var runs atomic.Int64
	s := NewScheduler(func(context.Context, Routine) error {
		runs.Add(1)
		return nil
	}, clock.Now)
	r := baseRoutine()
	r.Interval = 30 * time.Minute
	r.QuietStart, r.QuietEnd = 23, 7 // 23:00–07:00 静默
	s.Add(r)

	// 到达 23:30（落入静默窗口）→ 跳过，不执行
	clock.Set(time.Date(2026, 12, 29, 23, 30, 0, 0, time.UTC))
	if n := s.Tick(context.Background()); n != 1 {
		t.Fatalf("quiet tick should still claim, got %d", n)
	}
	if got := runs.Load(); got != 0 {
		t.Fatalf("quiet window executed %d times", got)
	}
	got := s.List()
	if got[0].LastStatus != StatusQuiet {
		t.Fatalf("status=%s", got[0].LastStatus)
	}
	want := time.Date(2026, 12, 30, 7, 0, 0, 0, time.UTC)
	if !got[0].NextRunAt.Equal(want) {
		t.Fatalf("next=%v want %v", got[0].NextRunAt, want)
	}
	// 07:00 醒来后正常执行
	clock.Set(want)
	if n := s.Tick(context.Background()); n != 1 {
		t.Fatalf("post-quiet tick fired %d", n)
	}
	if got := runs.Load(); got != 1 {
		t.Fatalf("post-quiet runs=%d", got)
	}
}

func TestQuietHoursWrapMidnight(t *testing.T) {
	r := baseRoutine()
	r.QuietStart, r.QuietEnd = 23, 7
	if !inQuiet(r, time.Date(2026, 1, 1, 2, 0, 0, 0, time.UTC)) {
		t.Fatal("02:00 must be quiet")
	}
	if !inQuiet(r, time.Date(2026, 1, 1, 23, 0, 0, 0, time.UTC)) {
		t.Fatal("23:00 must be quiet")
	}
	if inQuiet(r, time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)) {
		t.Fatal("12:00 must be awake")
	}
}

func TestConcurrentTicksNoOverlap(t *testing.T) {
	base := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	clock := newClock(base)
	var inFlight, maxInFlight atomic.Int64
	s := NewScheduler(func(ctx context.Context, r Routine) error {
		cur := inFlight.Add(1)
		for {
			old := maxInFlight.Load()
			if cur <= old || maxInFlight.CompareAndSwap(old, cur) {
				break
			}
		}
		time.Sleep(30 * time.Millisecond)
		inFlight.Add(-1)
		return nil
	}, clock.Now)
	s.Add(baseRoutine())

	clock.Set(base.Add(10 * time.Minute))
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.Tick(context.Background())
		}()
	}
	wg.Wait()
	if got := maxInFlight.Load(); got != 1 {
		t.Fatalf("max concurrent executions=%d want 1", got)
	}
}

func TestAddValidation(t *testing.T) {
	s := NewScheduler(nil, nil)
	if _, err := s.Add(Routine{BotID: "b", Prompt: "p"}); err == nil {
		t.Fatal("zero interval must be rejected")
	}
	if _, err := s.Add(Routine{Prompt: "p", Interval: time.Minute}); err == nil {
		t.Fatal("missing botId must be rejected")
	}
}
