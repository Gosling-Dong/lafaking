package handoff

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Gosling-Dong/lafaking/internal/protocol"
	"github.com/Gosling-Dong/lafaking/internal/sandbox"
)

// fakeHub 模拟节点：支持 readFile（返回配置内容）与 writeFile（记录写入）。
type fakeHub struct {
	files map[string]string // readFile 返回
	wrote map[string]string // writeFile 记录
	errs  map[string]error  // deviceID → 强制错误
}

func (f *fakeHub) Execute(_ context.Context, deviceID string, req protocol.HostComputerRequest, _ func(protocol.HostComputerFrame)) (protocol.HostComputerFrame, error) {
	if err, ok := f.errs[deviceID]; ok {
		return protocol.HostComputerFrame{}, err
	}
	switch req.Method {
	case protocol.MethodReadFile:
		content, ok := f.files[req.Path]
		if !ok {
			return protocol.HostComputerFrame{Kind: protocol.FrameError, Message: "not found"}, nil
		}
		data, _ := json.Marshal(map[string]any{"content": content})
		return protocol.HostComputerFrame{Kind: protocol.FrameResult, Data: data}, nil
	case protocol.MethodWriteFile:
		f.wrote[req.File.Path] = req.File.Content
		data, _ := json.Marshal(map[string]any{"ok": true})
		return protocol.HostComputerFrame{Kind: protocol.FrameResult, Data: data}, nil
	}
	return protocol.HostComputerFrame{Kind: protocol.FrameError, Message: "unsupported"}, nil
}

func setup(t *testing.T) (*Handoff, *fakeHub, sandbox.ComputerRef) {
	t.Helper()
	hub := &fakeHub{files: map[string]string{}, wrote: map[string]string{}, errs: map[string]error{}}
	p := sandbox.NewInMemoryProvider()
	actx := sandbox.AdapterContext{BotID: "botA", Ctx: context.Background()}
	ref, err := p.Provision(sandbox.ProvisionRequest{BotID: "botA", HomePath: "/workspace"}, actx)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Prepare(ref, actx); err != nil {
		t.Fatal(err)
	}
	h := &Handoff{Node: hub, SBX: p}
	return h, hub, ref
}

func TestNodeToSandboxCopiesFiles(t *testing.T) {
	h, hub, ref := setup(t)
	hub.files["notes/state.md"] = "进度：60%"
	hub.files["todos.md"] = "- [x] 配对\n- [ ] 巡检"

	rep := h.NodeToSandbox(context.Background(), "dev-1", "botA", ref,
		[]string{"notes/state.md", "todos.md"})
	if len(rep.Copied) != 2 || len(rep.Skipped) != 0 {
		t.Fatalf("report: %+v", rep)
	}
	actx := sandbox.AdapterContext{BotID: "botA", Ctx: context.Background()}
	data, err := h.SBX.ReadFile(ref, "notes/state.md", actx)
	if err != nil || string(data) != "进度：60%" {
		t.Fatalf("sandbox read: %v %q", err, data)
	}
}

func TestNodeToSandboxSkipsMissingAndBlocked(t *testing.T) {
	h, hub, ref := setup(t)
	hub.files["ok.md"] = "fine"

	rep := h.NodeToSandbox(context.Background(), "dev-1", "botA", ref,
		[]string{"ok.md", "missing.md", ".ssh/id_rsa", "../escape.txt", "/abs/path.txt"})
	if len(rep.Copied) != 1 || rep.Copied[0] != "ok.md" {
		t.Fatalf("copied: %v", rep.Copied)
	}
	if len(rep.Skipped) != 4 {
		t.Fatalf("skipped: %v", rep.Skipped)
	}
	joined := strings.Join(rep.Errors, ";")
	if !strings.Contains(joined, "blocked credential") || !strings.Contains(joined, "escapes the workspace") {
		t.Fatalf("errors: %s", joined)
	}
}

func TestSandboxToNodeCopiesFiles(t *testing.T) {
	h, hub, ref := setup(t)
	actx := sandbox.AdapterContext{BotID: "botA", Ctx: context.Background()}
	if err := h.SBX.WriteFile(ref, sandbox.PortableFile{Path: "report.md", Content: []byte("# 巡检报告")}, actx); err != nil {
		t.Fatal(err)
	}

	rep := h.SandboxToNode(context.Background(), "dev-1", "botA", ref, []string{"report.md"})
	if len(rep.Copied) != 1 || len(rep.Skipped) != 0 {
		t.Fatalf("report: %+v", rep)
	}
	if got := hub.wrote["report.md"]; got != "# 巡检报告" {
		t.Fatalf("node wrote: %q", got)
	}
}

func TestSandboxToNodeMissingFileSkipped(t *testing.T) {
	h, _, ref := setup(t)
	rep := h.SandboxToNode(context.Background(), "dev-1", "botA", ref, []string{"ghost.md"})
	if len(rep.Copied) != 0 || len(rep.Skipped) != 1 {
		t.Fatalf("report: %+v", rep)
	}
}

func TestNodeErrorFrameBecomesSkip(t *testing.T) {
	h, hub, ref := setup(t)
	hub.errs["dev-2"] = fmt.Errorf("device offline")
	rep := h.NodeToSandbox(context.Background(), "dev-2", "botA", ref, []string{"a.md"})
	if len(rep.Copied) != 0 || len(rep.Skipped) != 1 {
		t.Fatalf("report: %+v", rep)
	}
	if !strings.Contains(rep.Errors[0], "device offline") {
		t.Fatalf("errors: %v", rep.Errors)
	}
}

func TestSafePath(t *testing.T) {
	cases := []struct {
		p     string
		valid bool
	}{
		{"notes/a.md", true},
		{"a/b/c.txt", true},
		{"", false},
		{"/etc/passwd", false},
		{"../out.txt", false},
		{"a/../../out.txt", false},
		{".ssh/config", false},
		{".aws/credentials", false},
		{"docs/.ssh/x", false},
	}
	for _, c := range cases {
		err := SafePath(c.p)
		if c.valid && err != nil {
			t.Errorf("SafePath(%q) = %v, want nil", c.p, err)
		}
		if !c.valid && err == nil {
			t.Errorf("SafePath(%q) = nil, want error", c.p)
		}
	}
}

func TestMaxFileBytesCap(t *testing.T) {
	h, hub, ref := setup(t)
	h.MaxFileBytes = 16
	hub.files["big.md"] = strings.Repeat("x", 64)
	rep := h.NodeToSandbox(context.Background(), "dev-1", "botA", ref, []string{"big.md"})
	if len(rep.Copied) != 0 || len(rep.Skipped) != 1 {
		t.Fatalf("report: %+v", rep)
	}
	if !strings.Contains(rep.Errors[0], "exceeds 16 bytes") {
		t.Fatalf("errors: %v", rep.Errors)
	}
}
