package approval

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func fixedClock() func() time.Time {
	t := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	return func() time.Time { return t }
}

func TestDecideFlow(t *testing.T) {
	s := NewStore(WithClock(fixedClock()))
	a := s.Create("sp1", "bot1", "run1", "lafa", "rm draft file", "rm -rf draft", 0)
	if a.State != Pending {
		t.Fatalf("want pending, got %s", a.State)
	}
	st, err := s.Decide("user-9", a.ID, true)
	if err != nil || st != Approved {
		t.Fatalf("decide: %s %v", st, err)
	}
	got, _ := s.Get(a.ID)
	if got.State != Approved || got.DecidedBy != "user-9" {
		t.Fatalf("state=%s by=%s", got.State, got.DecidedBy)
	}
}

func TestDuplicateDecisionIdempotent(t *testing.T) {
	s := NewStore()
	a := s.Create("sp", "b", "r", "lafa", "s", "", time.Minute)
	if st, _ := s.Decide("u1", a.ID, true); st != Approved {
		t.Fatal("first must approve")
	}
	// duplicate click: idempotent, state unchanged
	st, err := s.Decide("u2", a.ID, false)
	if err != nil || st != Approved {
		t.Fatalf("duplicate decide changed state: %s %v", st, err)
	}
}

func TestConcurrentDecisions(t *testing.T) {
	s := NewStore()
	a := s.Create("sp", "b", "r", "lafa", "s", "", time.Minute)
	var wg sync.WaitGroup
	wins := make([]State, 64)
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			st, _ := s.Decide("actor", a.ID, i%2 == 0)
			wins[i] = st
		}(i)
	}
	wg.Wait()
	got, _ := s.Get(a.ID)
	for _, st := range wins {
		if st != got.State {
			t.Fatalf("all goroutines must observe the single terminal state %s, got %s", got.State, st)
		}
	}
	if got.State != Approved && got.State != Rejected {
		t.Fatalf("terminal state must be approved/rejected, got %s", got.State)
	}
}

func TestExpiry(t *testing.T) {
	base := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	var cur atomic.Int64
	cur.Store(base.UnixNano())
	s := NewStore(WithClock(func() time.Time { return time.Unix(0, cur.Load()) }))
	a := s.Create("sp", "b", "r", "lafa", "s", "", 100*time.Millisecond)

	// waiting waiter must get ErrExpired after TTL
	errCh := make(chan error, 1)
	go func() {
		_, err := s.Wait(context.Background(), a.ID)
		errCh <- err
	}()
	cur.Store(base.Add(time.Second).UnixNano())
	select {
	case err := <-errCh:
		if err != ErrExpired {
			t.Fatalf("want ErrExpired, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("waiter not woken on expiry")
	}
	got, _ := s.Get(a.ID)
	if got.State != Expired {
		t.Fatalf("want expired, got %s", got.State)
	}
}

func TestSweep(t *testing.T) {
	base := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	cur := base
	s := NewStore(WithClock(func() time.Time { return cur }))
	s.Create("sp", "b", "r", "lafa", "s1", "", time.Minute)
	s.Create("sp", "b", "r", "lafa", "s2", "", time.Minute)
	cur = base.Add(2 * time.Minute)
	if n := s.Sweep(); n != 2 {
		t.Fatalf("sweep expired %d, want 2", n)
	}
}

func TestCancelWhileWaiting(t *testing.T) {
	s := NewStore()
	a := s.Create("sp", "b", "r", "lafa", "s", "", time.Minute)
	stCh := make(chan State, 1)
	go func() {
		st, err := s.Wait(context.Background(), a.ID)
		if err == nil {
			stCh <- st
		} else {
			stCh <- ""
		}
	}()
	time.Sleep(10 * time.Millisecond)
	s.Cancel(a.ID)
	select {
	case st := <-stCh:
		if st != Cancelled {
			t.Fatalf("want cancelled, got %q", st)
		}
	case <-time.After(time.Second):
		t.Fatal("waiter not woken on cancel")
	}
}

func TestWaitContextCancelCancelsApproval(t *testing.T) {
	s := NewStore()
	a := s.Create("sp", "b", "r", "lafa", "s", "", time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	st, err := s.Wait(ctx, a.ID)
	if err == nil {
		t.Fatal("ctx expiry must error")
	}
	got, _ := s.Get(a.ID)
	if got.State != Cancelled {
		t.Fatalf("approval must be cancelled on ctx expiry, got %s (waited state %q)", got.State, st)
	}
}

func TestEvents(t *testing.T) {
	events := make(chan Event, 8)
	s := NewStore(WithOnChange(func(e Event) { events <- e }))
	a := s.Create("sp", "b", "r", "lafa", "s", "", time.Minute)
	s.Decide("u", a.ID, false)
	close(events)
	n := 0
	for range events {
		n++
	}
	if n != 2 {
		t.Fatalf("want 2 events (pending+rejected), got %d", n)
	}
}
