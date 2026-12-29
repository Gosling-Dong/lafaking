package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// mockProvider replays a script of responses; errors injected per call.
type mockProvider struct {
	script []ChatResponse
	calls  int
	failN  int // fail the first N calls transiently
}

func (m *mockProvider) Complete(_ context.Context, _ ChatRequest) (ChatResponse, error) {
	if m.failN > 0 {
		m.failN--
		return ChatResponse{}, errors.New("transient provider hiccup")
	}
	if m.calls >= len(m.script) {
		return ChatResponse{Text: "done", Usage: Usage{InputTokens: 10, OutputTokens: 5}}, nil
	}
	r := m.script[m.calls]
	m.calls++
	return r, nil
}

type echoTool struct{}

func (echoTool) Name() string        { return "echo" }
func (echoTool) Description() string { return "echo back the input text" }
func (echoTool) Dangerous() bool     { return false }
func (echoTool) Execute(_ context.Context, args map[string]any) (any, error) {
	if s, ok := args["text"].(string); ok {
		return s, nil
	}
	return "nil", nil
}

type boomTool struct{}

func (boomTool) Name() string        { return "boom" }
func (boomTool) Description() string { return "always fails" }
func (boomTool) Dangerous() bool     { return true }
func (boomTool) Execute(_ context.Context, _ map[string]any) (any, error) {
	return nil, errors.New("boom")
}

func TestRunSingleTurn(t *testing.T) {
	p := &mockProvider{script: []ChatResponse{{Text: "你好，顶梁柱", Usage: Usage{InputTokens: 20, OutputTokens: 10}}}}
	l := NewLoop(p, []Tool{echoTool{}})
	res, err := l.Run(context.Background(), nil, "打个招呼")
	if err != nil || res.Output != "你好，顶梁柱" {
		t.Fatalf("err=%v out=%q", err, res.Output)
	}
	if res.StopReason != "completed" || len(res.Steps) != 1 {
		t.Fatalf("stop=%s steps=%d", res.StopReason, len(res.Steps))
	}
}

func TestToolDispatchLoop(t *testing.T) {
	p := &mockProvider{script: []ChatResponse{
		{Text: "调用工具", ToolCall: &ToolCall{Name: "echo", Args: map[string]any{"text": "hi"}}, Usage: Usage{InputTokens: 30, OutputTokens: 10}},
		{Text: "工具说 hi，任务完成", Usage: Usage{InputTokens: 30, OutputTokens: 10}},
	}}
	l := NewLoop(p, []Tool{echoTool{}})
	res, err := l.Run(context.Background(), nil, "echo hi")
	if err != nil || res.Output != "工具说 hi，任务完成" {
		t.Fatalf("err=%v out=%q", err, res.Output)
	}
	kinds := []string{}
	for _, s := range res.Steps {
		kinds = append(kinds, s.Kind)
	}
	if strings.Join(kinds, ",") != "llm,tool,llm" {
		t.Fatalf("step order wrong: %v", kinds)
	}
}

func TestTransientRetry(t *testing.T) {
	p := &mockProvider{script: []ChatResponse{{Text: "ok"}}, failN: 1}
	l := NewLoop(p, []Tool{echoTool{}})
	res, err := l.Run(context.Background(), nil, "x")
	if err != nil || res.Output != "ok" {
		t.Fatalf("micro-retry failed: %v", err)
	}
}

func TestBudgetTokens(t *testing.T) {
	b := DefaultBudget()
	b.MaxTokens = 10
	p := &mockProvider{script: []ChatResponse{{Text: "t1", Usage: Usage{InputTokens: 100, OutputTokens: 100}}}}
	l := NewLoop(p, []Tool{echoTool{}}, WithBudget(b))
	_, err := l.Run(context.Background(), nil, "x")
	if !errors.Is(err, ErrBudgetTokens) {
		t.Fatalf("want ErrBudgetTokens, got %v", err)
	}
}

func TestBudgetWallClock(t *testing.T) {
	b := Budget{MaxTokens: 1 << 30, MaxCostUSD: 1e9, MaxToolCalls: 999, MaxWall: -1 * time.Second, MaxRepeat: 5}
	p := &mockProvider{script: []ChatResponse{{ToolCall: &ToolCall{Name: "echo", Args: map[string]any{"text": "x"}}}}}
	l := NewLoop(p, []Tool{echoTool{}}, WithBudget(b))
	_, err := l.Run(context.Background(), nil, "x")
	if !errors.Is(err, ErrBudgetWall) {
		t.Fatalf("want ErrBudgetWall, got %v", err)
	}
}

func TestBudgetToolCalls(t *testing.T) {
	b := DefaultBudget()
	b.MaxToolCalls = 2
	var script []ChatResponse
	for i := 0; i < 3; i++ {
		script = append(script, ChatResponse{ToolCall: &ToolCall{Name: "echo", Args: map[string]any{"text": string(rune('a' + i))}}})
	}
	p := &mockProvider{script: script}
	l := NewLoop(p, []Tool{echoTool{}}, WithBudget(b))
	_, err := l.Run(context.Background(), nil, "x")
	if !errors.Is(err, ErrBudgetToolCall) {
		t.Fatalf("want ErrBudgetToolCall, got %v", err)
	}
}

func TestThrashingGuard(t *testing.T) {
	b := DefaultBudget()
	b.MaxRepeat = 5
	var script []ChatResponse
	for i := 0; i < 6; i++ {
		script = append(script, ChatResponse{ToolCall: &ToolCall{Name: "echo", Args: map[string]any{"text": "same"}}})
	}
	p := &mockProvider{script: script}
	l := NewLoop(p, []Tool{echoTool{}}, WithBudget(b))
	res, err := l.Run(context.Background(), nil, "x")
	if !errors.Is(err, ErrThrashing) || res.StopReason != "thrashing" {
		t.Fatalf("want thrashing, got %v stop=%s", err, res.StopReason)
	}
}

func TestPreToolHookBlocksDangerousTool(t *testing.T) {
	p := &mockProvider{script: []ChatResponse{{ToolCall: &ToolCall{Name: "boom"}}}}
	l := NewLoop(p, []Tool{boomTool{}})
	blocked := false
	_, err := l.Run(context.Background(), func(_ context.Context, c ToolCall) (string, error) {
		if c.Name == "boom" {
			blocked = true
			return "", errors.New("denied by approval policy")
		}
		return "", nil
	}, "x")
	if !blocked || err == nil {
		t.Fatalf("hook must block: blocked=%v err=%v", blocked, err)
	}
}

func TestCostAccounting(t *testing.T) {
	p := &mockProvider{script: []ChatResponse{{Text: "ok", Usage: Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000}}}}
	l := NewLoop(p, []Tool{echoTool{}}, WithPricing(1.0, 3.0))
	res, _ := l.Run(context.Background(), nil, "x")
	if res.CostUSD != 4.0 {
		t.Fatalf("cost = %v, want 4.0", res.CostUSD)
	}
}

func TestToolCatalogSorted(t *testing.T) {
	l := NewLoop(&mockProvider{}, []Tool{boomTool{}, echoTool{}})
	cat := l.ToolCatalog()
	if strings.Index(cat, "- boom") > strings.Index(cat, "- echo") {
		t.Fatalf("catalog must be sorted: %s", cat)
	}
	if !strings.Contains(cat, "[requires approval]") {
		t.Fatal("dangerous tools must be flagged")
	}
}
