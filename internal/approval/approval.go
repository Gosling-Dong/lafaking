// Package approval implements the Ask/Auto/Never human-approval state machine.
//
// States: pending -> approved | rejected | expired | cancelled.
// Guarantees: TTL expiry, idempotent duplicate decisions (first one wins),
// concurrency-safe transitions, and waiters resumed on terminal state.
package approval

import (
	"context"
	"errors"
	"sync"
	"time"
)

type State string

const (
	Pending   State = "pending"
	Approved  State = "approved"
	Rejected  State = "rejected"
	Expired   State = "expired"
	Cancelled State = "cancelled"
)

func (s State) Terminal() bool { return s != Pending && s != "" }

var (
	ErrNotFound = errors.New("approval not found")
	ErrExpired  = errors.New("approval expired")
)

// Approval is the durable record.
type Approval struct {
	ID             string    `json:"approvalId"`
	SpaceID        string    `json:"spaceId"`
	BotID          string    `json:"botId"`
	RunID          string    `json:"runId"`
	BotName        string    `json:"botName"`
	Summary        string    `json:"summary"`
	CommandPreview string    `json:"commandPreview,omitempty"`
	State          State     `json:"state"`
	CreatedAt      time.Time `json:"createdAt"`
	ExpiresAt      time.Time `json:"expiresAt"`
	DecidedAt      time.Time `json:"decidedAt,omitempty"`
	DecidedBy      string    `json:"decidedBy,omitempty"`
}

// Event is emitted on every transition (consumed by the SSE fan-out).
type Event struct {
	Approval *Approval `json:"approval"`
	Previous State     `json:"previous"`
}

type Store struct {
	mu       sync.Mutex
	items    map[string]*Approval
	waiters  map[string][]chan State
	seq      int
	now      func() time.Time
	onChange func(Event)
}

type Option func(*Store)

func WithClock(now func() time.Time) Option { return func(s *Store) { s.now = now } }
func WithOnChange(fn func(Event)) Option    { return func(s *Store) { s.onChange = fn } }

// NewStore builds an approval store; ttl is the default card TTL (0 = 5m).
func NewStore(opts ...Option) *Store {
	s := &Store{items: map[string]*Approval{}, waiters: map[string][]chan State{}, now: time.Now}
	for _, o := range opts {
		o(s)
	}
	return s
}

func (s *Store) Create(spaceID, botID, runID, botName, summary, preview string, ttl time.Duration) *Approval {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	a := &Approval{
		ID: "apr-" + summaryID(s.seq), SpaceID: spaceID, BotID: botID, RunID: runID,
		BotName: botName, Summary: summary, CommandPreview: preview,
		State: Pending, CreatedAt: s.now(), ExpiresAt: s.now().Add(ttl),
	}
	s.items[a.ID] = a
	s.emitLocked(nil, a)
	return a
}

// Get returns the approval, lazily expiring it if past TTL.
func (s *Store) Get(id string) (*Approval, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getLocked(id)
}

// Decide applies an approval decision. First decision wins; duplicates are
// idempotent no-ops returning the current state (nil error).
func (s *Store) Decide(actor, id string, approve bool) (State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.getLocked(id)
	if err != nil {
		return "", err
	}
	if a.State.Terminal() {
		return a.State, nil // idempotent duplicate click
	}
	next := Rejected
	if approve {
		next = Approved
	}
	prev := a.State
	a.State = next
	a.DecidedAt = s.now()
	a.DecidedBy = actor
	s.wakeLocked(id, next)
	s.emitLocked(&prev, a)
	return next, nil
}

// Cancel withdraws a pending approval (e.g. run cancelled while waiting).
func (s *Store) Cancel(id string) (State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.getLocked(id)
	if err != nil {
		return "", err
	}
	if a.State.Terminal() {
		return a.State, nil
	}
	prev := a.State
	a.State = Cancelled
	a.DecidedAt = s.now()
	a.DecidedBy = "system"
	s.wakeLocked(id, Cancelled)
	s.emitLocked(&prev, a)
	return Cancelled, nil
}

// Wait blocks until the approval reaches a terminal state or ctx expires.
// A TTL-expired approval returns ErrExpired instead of a state.
func (s *Store) Wait(ctx context.Context, id string) (State, error) {
	s.mu.Lock()
	a, err := s.getLocked(id)
	if err != nil {
		s.mu.Unlock()
		return "", err
	}
	if a.State.Terminal() {
		st := a.State
		s.mu.Unlock()
		if st == Expired {
			return "", ErrExpired
		}
		return st, nil
	}
	ch := make(chan State, 1)
	s.waiters[id] = append(s.waiters[id], ch)
	expiresIn := a.ExpiresAt.Sub(s.now())
	if expiresIn < 0 {
		expiresIn = 0
	}
	s.mu.Unlock()

	// Janitor: guarantee waiters wake on TTL even with no external traffic.
	timer := time.AfterFunc(expiresIn, func() { s.Sweep() })
	defer timer.Stop()

	select {
	case st := <-ch:
		if st == Expired {
			return "", ErrExpired
		}
		return st, nil
	case <-ctx.Done():
		st, _ := s.Cancel(id)
		return st, ctx.Err()
	}
}

// Sweep expires every pending approval past its TTL (janitor / tick entry point).
func (s *Store) Sweep() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for id, a := range s.items {
		if a.State == Pending && !s.now().Before(a.ExpiresAt) {
			prev := a.State
			a.State = Expired
			a.DecidedAt = s.now()
			a.DecidedBy = "system"
			s.wakeLocked(id, Expired)
			s.emitLocked(&prev, a)
			n++
		}
	}
	return n
}

// Pending returns all pending approvals (dev listing; pg store scopes by space).
func (s *Store) Pending() []*Approval {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*Approval, 0)
	for _, a := range s.items {
		if a.State == Pending && s.now().Before(a.ExpiresAt) {
			out = append(out, clone(a))
		}
	}
	return out
}

func (s *Store) getLocked(id string) (*Approval, error) {
	a, ok := s.items[id]
	if !ok {
		return nil, ErrNotFound
	}
	if a.State == Pending && !s.now().Before(a.ExpiresAt) {
		a.State = Expired
		a.DecidedAt = s.now()
		a.DecidedBy = "system"
		s.wakeLocked(id, Expired)
		s.emitLocked(nil, a)
	}
	return a, nil
}

func (s *Store) wakeLocked(id string, st State) {
	for _, ch := range s.waiters[id] {
		ch <- st
	}
	delete(s.waiters, id)
}

func (s *Store) emitLocked(prev *State, a *Approval) {
	if s.onChange == nil {
		return
	}
	p := Pending
	if prev != nil {
		p = *prev
	}
	s.onChange(Event{Approval: clone(a), Previous: p}) // synchronous: keeps event order deterministic
}

func clone(a *Approval) *Approval { c := *a; return &c }

func summaryID(seq int) string {
	return time.Now().UTC().Format("20060102150405") + "-" + itoa(seq)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
