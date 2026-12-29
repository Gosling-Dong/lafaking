// Package routine implements P1-3 scheduled routines: interval-based dispatch
// with idempotent lastRun bookkeeping, failure retry with exponential backoff,
// and quiet-hour suppression. 同一 routine 同一窗口只触发一次（幂等），
// 执行互斥由 per-routine in-flight 守卫 + per-bot 执行租约（internal/lease）共同保证。
package routine

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Routine is a scheduled recurring task bound to one bot.
type Routine struct {
	ID         string        `json:"id"`
	SpaceID    string        `json:"spaceId"`
	BotID      string        `json:"botId"`
	Name       string        `json:"name"`
	Prompt     string        `json:"prompt"`
	Interval   time.Duration `json:"interval"`
	QuietStart int           `json:"quietStart"` // hour 0-23; QuietStart==QuietEnd => disabled
	QuietEnd   int           `json:"quietEnd"`
	MaxRetries int           `json:"maxRetries"`
	Backoff    time.Duration `json:"backoff"`

	// runtime state (idempotency bookkeeping)
	LastRunAt           time.Time `json:"lastRunAt,omitempty"`
	NextRunAt           time.Time `json:"nextRunAt"`
	LastStatus          string    `json:"lastStatus,omitempty"`
	LastError           string    `json:"lastError,omitempty"`
	ConsecutiveFailures int       `json:"consecutiveFailures"`
	Paused              bool      `json:"paused"`
}

// Status values.
const (
	StatusOK     = "ok"
	StatusRetry  = "retry-scheduled"
	StatusFailed = "failed"
	StatusQuiet  = "quiet-skipped"
)

// Executor runs one routine occurrence (server wires this to the agent loop).
type Executor func(ctx context.Context, r Routine) error

// Scheduler dispatches due routines on Tick.
type Scheduler struct {
	mu       sync.Mutex
	routines map[string]*Routine
	exec     Executor
	now      func() time.Time
	running  map[string]bool // per-routine in-flight guard
	persist  Persistence     // optional: save-on-mutation
	leader   LeaderElector   // optional: multi-replica election
}

func NewScheduler(exec Executor, now func() time.Time) *Scheduler {
	if now == nil {
		now = time.Now
	}
	return &Scheduler{
		routines: map[string]*Routine{},
		exec:     exec,
		now:      now,
		running:  map[string]bool{},
	}
}

var (
	ErrNotFound        = errors.New("routine not found")
	ErrInvalidInterval = errors.New("interval must be positive")
)

// Add registers a routine; first run is due after one full interval.
func (s *Scheduler) Add(r Routine) (*Routine, error) {
	if r.BotID == "" || r.Prompt == "" || r.Interval <= 0 {
		return nil, fmt.Errorf("botId, prompt and positive interval required")
	}
	if r.Backoff <= 0 {
		r.Backoff = 30 * time.Second
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r.ID = fmt.Sprintf("rt-%d", len(s.routines)+1)
	r.NextRunAt = s.now().Add(r.Interval)
	stored := r
	s.routines[r.ID] = &stored
	s.savePersistLocked()
	return &stored, nil
}

func (s *Scheduler) Get(id string) (Routine, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.routines[id]
	if !ok {
		return Routine{}, false
	}
	return *r, true
}

func (s *Scheduler) List() []Routine {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Routine, 0, len(s.routines))
	for _, r := range s.routines {
		out = append(out, *r)
	}
	return out
}

// Tick scans all routines and fires the due ones synchronously.
// Returns the number of executions actually started.
func (s *Scheduler) Tick(ctx context.Context) int {
	now := s.now()
	s.mu.Lock()
	due := []*Routine{}
	for _, r := range s.routines {
		if r.Paused {
			continue // 暂停的例程不参与调度
		}
		if !r.NextRunAt.After(now) && !s.running[r.ID] {
			due = append(due, r)
			s.running[r.ID] = true // claim before releasing the lock
		}
	}
	s.mu.Unlock()

	fired := 0
	for _, r := range due {
		s.fire(ctx, r, now)
		fired++
	}
	// book 后持久化
	s.savePersist()
	return fired
}

// fire runs one occurrence and books the outcome (idempotent: NextRunAt
// always advances past `now`, so later ticks in the same window no-op).
func (s *Scheduler) fire(ctx context.Context, r *Routine, now time.Time) {
	defer func() {
		s.mu.Lock()
		delete(s.running, r.ID)
		s.mu.Unlock()
	}()

	if inQuiet(*r, now) {
		s.book(r, func() {
			r.LastStatus = StatusQuiet
			r.NextRunAt = nextAwake(*r, now)
		})
		return
	}

	var runErr error
	if s.exec != nil {
		runErr = s.exec(ctx, *r)
	}
	s.book(r, func() {
		r.LastRunAt = now
		if runErr == nil {
			r.LastStatus = StatusOK
			r.LastError = ""
			r.ConsecutiveFailures = 0
			r.NextRunAt = now.Add(r.Interval)
			return
		}
		r.LastError = runErr.Error()
		r.ConsecutiveFailures++
		if r.ConsecutiveFailures <= r.MaxRetries {
			r.LastStatus = StatusRetry
			r.NextRunAt = now.Add(r.Backoff << (r.ConsecutiveFailures - 1)) // exponential
		} else {
			r.LastStatus = StatusFailed
			r.ConsecutiveFailures = 0 // 重试耗尽后下一窗口重新开始
			r.NextRunAt = now.Add(r.Interval)
		}
	})
}

// book applies a mutation under the lock (r was claimed by Tick).
func (s *Scheduler) book(r *Routine, mut func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	stored, ok := s.routines[r.ID]
	if !ok {
		return
	}
	mut()
	*stored = *r
}

// Start launches the dispatch loop until ctx is cancelled.
// 配置了 LeaderElector 时，非 leader 副本每 tick 只做一次尝试性续约竞争，
// 不执行任何 routine。
func (s *Scheduler) Start(ctx context.Context, tickEvery time.Duration) {
	go func() {
		tk := time.NewTicker(tickEvery)
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
				if s.isLeader(ctx) {
					s.Tick(ctx)
				}
			}
		}
	}()
}

func (s *Scheduler) isLeader(ctx context.Context) bool {
	s.mu.Lock()
	e := s.leader
	s.mu.Unlock()
	if e == nil {
		return true // 单副本默认
	}
	return e.TryAcquire(ctx)
}

// ---------- quiet hours ----------

func inQuiet(r Routine, t time.Time) bool {
	if r.QuietStart == r.QuietEnd {
		return false
	}
	h := t.Hour()
	if r.QuietStart < r.QuietEnd {
		return h >= r.QuietStart && h < r.QuietEnd
	}
	return h >= r.QuietStart || h < r.QuietEnd // 跨午夜窗口 [start, end)
}

// nextAwake returns the next moment the quiet window ends (>= t + 1min guard
// is applied by the caller through NextRunAt semantics).
func nextAwake(r Routine, t time.Time) time.Time {
	if r.QuietStart == r.QuietEnd {
		return t.Add(time.Minute)
	}
	midnight := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
	end := midnight.Add(time.Duration(r.QuietEnd) * time.Hour)
	if !end.After(t) {
		end = end.Add(24 * time.Hour)
	}
	return end
}
