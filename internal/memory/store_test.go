package memory

import (
	"errors"
	"sync"
	"testing"
)

func TestCreateReadUpdate(t *testing.T) {
	s := NewStore(t.TempDir())
	e, err := s.Write("botA", "# 事实\n用户喜欢 Go。", "agent", 0)
	if err != nil || e.Version != 1 {
		t.Fatalf("create: %v v=%d", err, e.Version)
	}
	got, err := s.Read("botA")
	if err != nil || got.Version != 1 || got.Content == "" {
		t.Fatalf("read: %v %+v", err, got)
	}
	e, err = s.Write("botA", got.Content+"\n补充：喜欢表格。", "agent", got.Version)
	if err != nil || e.Version != 2 {
		t.Fatalf("update: %v v=%d", err, e.Version)
	}
	vs, _ := s.Versions("botA")
	if len(vs) != 1 || vs[0] != 1 {
		t.Fatalf("versions: %v", vs)
	}
}

func TestOptimisticLockConflict(t *testing.T) {
	s := NewStore(t.TempDir())
	s.Write("botA", "v1", "agent", 0)
	// human edits concurrently (stale expected version)
	_, err := s.Write("botA", "human edit", "human", 0)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("want conflict, got %v", err)
	}
	// correct version succeeds
	e, err := s.Write("botA", "human edit v2", "human", 1)
	if err != nil || e.Version != 2 {
		t.Fatalf("after conflict: %v v=%d", err, e.Version)
	}
}

func TestConcurrentWritersExactlyOneWins(t *testing.T) {
	s := NewStore(t.TempDir())
	s.Write("botA", "base", "agent", 0)
	var wg sync.WaitGroup
	wins := 0
	var mu sync.Mutex
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e, err := s.Write("botA", "writer", "agent", 1)
			if err == nil && e.Version == 2 {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("exactly one concurrent writer must win, got %d", wins)
	}
}

func TestNamespaceIsolation(t *testing.T) {
	s := NewStore(t.TempDir())
	s.Write("botA", "A 的记忆", "agent", 0)
	a, _ := s.Read("botA")
	b, _ := s.Read("botB")
	if a.Content == b.Content {
		t.Fatal("namespaces must be isolated")
	}
	if _, err := s.Write("../escape", "x", "agent", 0); err == nil {
		t.Fatal("path traversal must be rejected")
	}
}

func TestEmptyStore(t *testing.T) {
	s := NewStore(t.TempDir())
	e, err := s.Read("ghost")
	if err != nil || e.Version != 0 || e.Content != "" {
		t.Fatalf("empty: %v %+v", err, e)
	}
}
