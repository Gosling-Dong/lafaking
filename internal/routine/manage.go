// manage.go implements routine lifecycle management: update / pause / resume /
// delete (P3-2 例程管理 API 底座)。所有变更经锁内修改并同步落盘。
package routine

import (
	"time"
)

// UpdateInput 是允许变更的字段（零值表示不修改）。Paused 单独提供方法，
// 此处不参与部分更新语义。
type UpdateInput struct {
	Name       *string
	Prompt     *string
	Interval   *time.Duration
	QuietStart *int
	QuietEnd   *int
	MaxRetries *int
	Backoff    *time.Duration
}

func (s *Scheduler) Update(id string, in UpdateInput) (Routine, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.routines[id]
	if !ok {
		return Routine{}, ErrNotFound
	}
	if in.Name != nil && *in.Name != "" {
		r.Name = *in.Name
	}
	if in.Prompt != nil && *in.Prompt != "" {
		r.Prompt = *in.Prompt
	}
	if in.Interval != nil {
		if *in.Interval <= 0 {
			return Routine{}, ErrInvalidInterval
		}
		r.Interval = *in.Interval
		// interval 变更后重新对齐下一次窗口（以 now 为基准）
		r.NextRunAt = s.now().Add(*in.Interval)
	}
	if in.QuietStart != nil {
		r.QuietStart = *in.QuietStart
	}
	if in.QuietEnd != nil {
		r.QuietEnd = *in.QuietEnd
	}
	if in.MaxRetries != nil {
		r.MaxRetries = *in.MaxRetries
	}
	if in.Backoff != nil && *in.Backoff > 0 {
		r.Backoff = *in.Backoff
	}
	stored := *r
	s.routines[id] = &stored
	s.savePersistLocked()
	return stored, nil
}

// Pause 暂停例程：NextRunAt 置零值并在 Tick 扫描中跳过；恢复时重排窗口。
func (s *Scheduler) Pause(id string) (Routine, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.routines[id]
	if !ok {
		return Routine{}, ErrNotFound
	}
	r.Paused = true
	stored := *r
	s.routines[id] = &stored
	s.savePersistLocked()
	return stored, nil
}

func (s *Scheduler) Resume(id string) (Routine, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.routines[id]
	if !ok {
		return Routine{}, ErrNotFound
	}
	r.Paused = false
	r.NextRunAt = s.now().Add(r.Interval) // 恢复从现在起重新计时
	r.ConsecutiveFailures = 0
	stored := *r
	s.routines[id] = &stored
	s.savePersistLocked()
	return stored, nil
}

func (s *Scheduler) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.routines[id]; !ok {
		return ErrNotFound
	}
	delete(s.routines, id)
	s.savePersistLocked()
	return nil
}
