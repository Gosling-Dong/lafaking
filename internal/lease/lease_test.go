package lease

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Gosling-Dong/lafaking/internal/sandbox"
)

func TestAcquireExclusive(t *testing.T) {
	m := NewManager(NewInMemoryStore(), time.Minute)
	ctx := context.Background()
	if err := m.AcquireForRun(ctx, "botA", "run-1"); err != nil {
		t.Fatalf("acquire: %v", err)
	}
	// second run on the same bot must be refused
	if err := m.AcquireForRun(ctx, "botA", "run-2"); !errors.Is(err, ErrBusy) {
		t.Fatalf("want ErrBusy, got %v", err)
	}
	h, _ := m.BusyHolder(ctx, "botA")
	if h != "run:run-1" {
		t.Fatalf("holder=%q", h)
	}
	// different bot is unaffected
	if err := m.AcquireForRun(ctx, "botB", "run-2"); err != nil {
		t.Fatalf("botB: %v", err)
	}
}

func TestReleaseAllowsReacquire(t *testing.T) {
	m := NewManager(NewInMemoryStore(), time.Minute)
	ctx := context.Background()
	m.AcquireForRun(ctx, "botA", "run-1")
	// wrong owner release must fail
	if err := m.Store.Release(ctx, m.key("botA"), "run:run-9"); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("want ErrNotOwner, got %v", err)
	}
	m.ReleaseAfterRun(ctx, "botA", "run-1")
	if err := m.AcquireForRun(ctx, "botA", "run-2"); err != nil {
		t.Fatalf("reacquire: %v", err)
	}
}

func TestTTLExpiryAllowsTakeover(t *testing.T) {
	base := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	var cur atomic.Int64
	cur.Store(base.UnixNano())
	st := &InMemoryStore{m: map[string]memEntry{}, now: func() time.Time { return time.Unix(0, cur.Load()) }}
	m := NewManager(st, 100*time.Millisecond)
	ctx := context.Background()
	m.AcquireForRun(ctx, "botA", "run-1")
	cur.Store(base.Add(time.Second).UnixNano()) // lease expired
	if err := m.AcquireForRun(ctx, "botA", "run-2"); err != nil {
		t.Fatalf("takeover after TTL: %v", err)
	}
}

func TestConcurrentAcquireExactlyOne(t *testing.T) {
	m := NewManager(NewInMemoryStore(), time.Minute)
	ctx := context.Background()
	var wg sync.WaitGroup
	winners := 0
	var mu sync.Mutex
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if err := m.AcquireForRun(ctx, "botA", fmt.Sprintf("run-%d", i)); err == nil {
				mu.Lock()
				winners++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	if winners != 1 {
		t.Fatalf("exactly one acquirer must win, got %d", winners)
	}
}

// TestSandboxHandoffSnapshot：沙箱⇄沙箱交棒——旧机 exportWorkspace → 新机 importWorkspace。
func TestSandboxHandoffSnapshot(t *testing.T) {
	ctx := context.Background()
	p := sandbox.NewInMemoryProvider()
	actx := sandbox.AdapterContext{OperationID: "handoff", BotID: "botA", Ctx: ctx}

	oldRef, err := p.Provision(sandbox.ProvisionRequest{BotID: "botA", HomePath: "/workspace"}, actx)
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Prepare(oldRef, actx)
	_ = p.WriteFile(oldRef, sandbox.PortableFile{Path: "notes/state.md", Content: []byte("进度：60%")}, actx)

	newRef, err := p.Provision(sandbox.ProvisionRequest{BotID: "botA", HomePath: "/workspace"}, actx)
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Prepare(newRef, actx)
	// 交棒快照必须在旧机仍在运行时执行
	if err := HandoffSnapshot(ctx, p, oldRef, newRef); err != nil {
		t.Fatal(err)
	}
	_ = p.Stop(oldRef, actx)

	data, err := p.ReadFile(newRef, "notes/state.md", actx)
	if err != nil || string(data) != "进度：60%" {
		t.Fatalf("handoff: %v %q", err, data)
	}
}

// TestRunLeaseSerializesServerRuns：接入 server 层的语义验证——同 bot 第二个 run 409。
func TestRunLeaseSerializesServerRuns(t *testing.T) {
	m := NewManager(NewInMemoryStore(), time.Minute)
	ctx := context.Background()
	must := m.AcquireForRun(ctx, "botA", "run-1")
	_ = must
	err := m.AcquireForRun(ctx, "botA", "run-2")
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("serialized runs required, got %v", err)
	}
	m.ReleaseAfterRun(ctx, "botA", "run-1")
	if err := m.AcquireForRun(ctx, "botA", "run-2"); err != nil {
		t.Fatalf("after release: %v", err)
	}
}

// HandoffSnapshot lives in lease.go (production code path).
