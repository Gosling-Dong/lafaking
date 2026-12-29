package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Gosling-Dong/lafaking/internal/gateway"
	"github.com/Gosling-Dong/lafaking/internal/memory"
	"github.com/Gosling-Dong/lafaking/internal/protocol"
	"github.com/Gosling-Dong/lafaking/internal/sandbox"
)

type fakeExec struct {
	lastReq *protocol.HostComputerRequest
	frame   protocol.HostComputerFrame
	err     error
}

func (f *fakeExec) Execute(_ context.Context, _ string, req protocol.HostComputerRequest, _ func(protocol.HostComputerFrame)) (protocol.HostComputerFrame, error) {
	f.lastReq = &req
	if f.err != nil {
		return protocol.HostComputerFrame{}, f.err
	}
	return f.frame, nil
}

var _ NodeExecutor = (*fakeExec)(nil)
var _ NodeExecutor = (*gateway.Hub)(nil)

func resultFrame(data map[string]any) protocol.HostComputerFrame {
	raw, _ := jsonMarshal(data)
	return protocol.HostComputerFrame{Kind: protocol.FrameResult, Data: raw}
}

func TestNodeReadFileTool(t *testing.T) {
	ex := &fakeExec{frame: resultFrame(map[string]any{"content": "hello"})}
	tool := &NodeReadFileTool{Exec: ex, DeviceID: "dev-1"}
	out, err := tool.Execute(context.Background(), map[string]any{"path": "notes/a.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if ex.lastReq.Method != protocol.MethodReadFile || ex.lastReq.Path != "notes/a.txt" {
		t.Fatalf("req: %+v", ex.lastReq)
	}
	if m := out.(map[string]any); m["content"] != "hello" {
		t.Fatalf("out: %v", out)
	}
	if tool.Dangerous() {
		t.Fatal("read must be non-dangerous")
	}
	if _, err := tool.Execute(context.Background(), map[string]any{}); err == nil {
		t.Fatal("missing path must error")
	}
}

func TestNodeExecuteTool(t *testing.T) {
	ex := &fakeExec{frame: resultFrame(map[string]any{"exitCode": 0})}
	tool := &NodeExecuteTool{Exec: ex, DeviceID: "dev-1"}
	if !tool.Dangerous() {
		t.Fatal("execute must be dangerous")
	}
	out, err := tool.Execute(context.Background(), map[string]any{"argv": []any{"ls", "-la"}})
	if err != nil {
		t.Fatal(err)
	}
	if ex.lastReq.Command == nil || len(ex.lastReq.Command.Argv) != 2 {
		t.Fatalf("argv: %+v", ex.lastReq.Command)
	}
	_ = out.(map[string]any)
	// string argv also accepted
	if _, err := tool.Execute(context.Background(), map[string]any{"argv": []string{"echo"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := tool.Execute(context.Background(), map[string]any{"argv": []any{}}); err == nil {
		t.Fatal("empty argv must error")
	}
}

func TestNodeRunCLITool(t *testing.T) {
	ex := &fakeExec{frame: resultFrame(map[string]any{"exitCode": 0})}
	tool := &NodeRunCLITool{Exec: ex, DeviceID: "dev-1"}
	if _, err := tool.Execute(context.Background(), map[string]any{"toolId": "claude", "prompt": "hi"}); err != nil {
		t.Fatal(err)
	}
	if ex.lastReq.CLI == nil || ex.lastReq.CLI.ToolID != "claude" {
		t.Fatalf("cli: %+v", ex.lastReq.CLI)
	}
	if _, err := tool.Execute(context.Background(), map[string]any{"toolId": "claude"}); err == nil {
		t.Fatal("missing prompt must error")
	}
}

func TestNodeEnvAndListClis(t *testing.T) {
	ex := &fakeExec{frame: resultFrame(map[string]any{"platform": "darwin"})}
	env := &NodeEnvironmentTool{Exec: ex, DeviceID: "dev-1"}
	if _, err := env.Execute(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	lc := &NodeListCLIsTool{Exec: ex, DeviceID: "dev-1"}
	if _, err := lc.Execute(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if ex.lastReq.Method != protocol.MethodListLocalClis {
		t.Fatalf("method: %s", ex.lastReq.Method)
	}
}

func TestNodeToolsErrorPath(t *testing.T) {
	ex := &fakeExec{err: errors.New("node offline")}
	tool := &NodeReadFileTool{Exec: ex, DeviceID: "dev-1"}
	if _, err := tool.Execute(context.Background(), map[string]any{"path": "x"}); err == nil {
		t.Fatal("offline must surface error")
	}
}

func TestMemoryToolsRoundtrip(t *testing.T) {
	s := memory.NewStore(t.TempDir())
	rt := &MemoryReadTool{Store: s, BotID: "botA"}
	wt := &MemoryWriteTool{Store: s, BotID: "botA"}
	if rt.Dangerous() || wt.Dangerous() {
		t.Fatal("memory tools are own-namespace workspace edits (non-dangerous)")
	}
	out, err := wt.Execute(context.Background(), map[string]any{"content": "v1", "expectedVersion": float64(0)})
	if err != nil {
		t.Fatal(err)
	}
	if out.(map[string]any)["version"].(int64) != 1 {
		t.Fatalf("version: %v", out)
	}
	r, _ := rt.Execute(context.Background(), nil)
	if r.(map[string]any)["content"] != "v1" {
		t.Fatalf("read: %v", r)
	}
	// conflict surfaces
	if _, err := wt.Execute(context.Background(), map[string]any{"content": "stale", "expectedVersion": float64(0)}); err == nil {
		t.Fatal("stale write must conflict")
	}
}

func TestSandboxExecuteTool(t *testing.T) {
	pool := NewSandboxPool(sandbox.NewInMemoryProvider())
	tool := &SandboxExecuteTool{Pool: pool, BotID: "botSbx"}
	out, err := tool.Execute(context.Background(), map[string]any{"argv": []string{"echo", "hi"}})
	if err != nil {
		t.Fatal(err)
	}
	m := out.(map[string]any)
	if m["exitCode"].(int) != 0 || m["stream"] != "hi\n" {
		t.Fatalf("out: %v", m)
	}
	// sandbox escape attempt blocked by guard
	if _, err := tool.Execute(context.Background(), map[string]any{"argv": []string{"curl", "http://169.254.169.254/"}}); err == nil {
		t.Fatal("metadata probe must be blocked")
	}
	// same bot reuses the same computer instance (per-agent isolation)
	if _, err := tool.Execute(context.Background(), map[string]any{"argv": []string{"echo", "again"}}); err != nil {
		t.Fatal(err)
	}
	if len(pool.refs) != 1 {
		t.Fatalf("pool must hold exactly one computer for botSbx, got %d", len(pool.refs))
	}
}

func TestNodeToolsCatalogShape(t *testing.T) {
	toolSet := NodeTools(&fakeExec{}, "dev-1")
	if len(toolSet) != 5 {
		t.Fatalf("want 5 node tools, got %d", len(toolSet))
	}
}

func TestJSONHelper(t *testing.T) {
	var m map[string]any
	if err := jsonUnmarshal([]byte(`{"a":1}`), &m); err != nil || m["a"].(float64) != 1 {
		t.Fatalf("jsonUnmarshal: %v %v", err, m)
	}
	if _, err := os.Stat(filepath.Join("x")); err != nil && !os.IsNotExist(err) {
		t.Fatal("unexpected stat error")
	}
}
