// Package tools implements the agent tool catalog: local-node tools (via the
// gateway tunnel), memory tools, and sandbox execution tools.
package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/Gosling-Dong/lafaking/internal/agent"
	"github.com/Gosling-Dong/lafaking/internal/gateway"
	"github.com/Gosling-Dong/lafaking/internal/memory"
	"github.com/Gosling-Dong/lafaking/internal/protocol"
)

// NodeExecutor is satisfied by *gateway.Hub.
type NodeExecutor interface {
	Execute(ctx context.Context, deviceID string, req protocol.HostComputerRequest, onFrame func(protocol.HostComputerFrame)) (protocol.HostComputerFrame, error)
}

var _ NodeExecutor = (*gateway.Hub)(nil)

func resultData(f protocol.HostComputerFrame) map[string]any {
	if f.Kind != protocol.FrameResult || len(f.Data) == 0 {
		return nil
	}
	var m map[string]any
	if err := jsonUnmarshal(f.Data, &m); err != nil {
		return nil
	}
	return m
}

// NodeReadFile reads a file inside the node workspace (read-only, Auto-allowed).
type NodeReadFileTool struct {
	Exec     NodeExecutor
	DeviceID string
}

func (t *NodeReadFileTool) Name() string { return "node_read_file" }
func (t *NodeReadFileTool) Description() string {
	return "read a UTF-8 text file inside the paired node workspace"
}
func (t *NodeReadFileTool) Dangerous() bool { return false }
func (t *NodeReadFileTool) Execute(ctx context.Context, args map[string]any) (any, error) {
	p, _ := args["path"].(string)
	if p == "" {
		return nil, fmt.Errorf("path is required")
	}
	maxBytes, _ := args["maxBytes"].(float64)
	f, err := t.Exec.Execute(ctx, t.DeviceID, protocol.HostComputerRequest{
		Method: protocol.MethodReadFile, Path: p, MaxBytes: int64(maxBytes),
	}, nil)
	if err != nil {
		return nil, err
	}
	return resultData(f), nil
}

// NodeExecuteTool runs a command on the node; requires approval (Ask).
type NodeExecuteTool struct {
	Exec     NodeExecutor
	DeviceID string
}

func (t *NodeExecuteTool) Name() string { return "node_execute" }
func (t *NodeExecuteTool) Description() string {
	return "execute a shell command on the paired user node (state-changing, requires approval)"
}
func (t *NodeExecuteTool) Dangerous() bool { return true }
func (t *NodeExecuteTool) Execute(ctx context.Context, args map[string]any) (any, error) {
	argv := toStrings(args["argv"])
	if len(argv) == 0 {
		return nil, fmt.Errorf("argv is required")
	}
	cwd, _ := args["cwd"].(string)
	var stdout strings.Builder
	f, err := t.Exec.Execute(ctx, t.DeviceID, protocol.HostComputerRequest{
		Method:  protocol.MethodExecute,
		Command: &protocol.HostCommandSpec{Argv: argv, Cwd: cwd},
	}, func(fr protocol.HostComputerFrame) {
		if fr.Kind == protocol.FrameStdout || fr.Kind == protocol.FrameStderr {
			stdout.WriteString(fr.Chunk)
		}
	})
	if err != nil {
		return nil, err
	}
	out := map[string]any{"stream": stdout.String()}
	if d := resultData(f); d != nil {
		out["result"] = d
	}
	return out, nil
}

// NodeRunCLITool invokes one of the six local coding CLIs at zero markup.
type NodeRunCLITool struct {
	Exec     NodeExecutor
	DeviceID string
}

func (t *NodeRunCLITool) Name() string { return "node_run_cli" }
func (t *NodeRunCLITool) Description() string {
	return "run a local coding CLI (claude/codex/agy/gemini/opencode/kimi) on the node (requires approval)"
}
func (t *NodeRunCLITool) Dangerous() bool { return true }
func (t *NodeRunCLITool) Execute(ctx context.Context, args map[string]any) (any, error) {
	toolID, _ := args["toolId"].(string)
	prompt, _ := args["prompt"].(string)
	if toolID == "" || prompt == "" {
		return nil, fmt.Errorf("toolId and prompt are required")
	}
	readOnly, _ := args["readOnly"].(bool)
	f, err := t.Exec.Execute(ctx, t.DeviceID, protocol.HostComputerRequest{
		Method: protocol.MethodRunLocalCli,
		CLI:    &protocol.LocalCliInvocation{ToolID: toolID, Prompt: prompt, ReadOnly: readOnly},
	}, nil)
	if err != nil {
		return nil, err
	}
	return resultData(f), nil
}

// NodeEnvironmentTool probes the paired node (read-only).
type NodeEnvironmentTool struct {
	Exec     NodeExecutor
	DeviceID string
}

func (t *NodeEnvironmentTool) Name() string { return "node_environment" }
func (t *NodeEnvironmentTool) Description() string {
	return "get the paired node environment (platform/arch/hostname)"
}
func (t *NodeEnvironmentTool) Dangerous() bool { return false }
func (t *NodeEnvironmentTool) Execute(ctx context.Context, _ map[string]any) (any, error) {
	f, err := t.Exec.Execute(ctx, t.DeviceID, protocol.HostComputerRequest{Method: protocol.MethodEnvironment}, nil)
	if err != nil {
		return nil, err
	}
	return resultData(f), nil
}

// NodeListCLIsTool discovers local coding CLIs (read-only).
type NodeListCLIsTool struct {
	Exec     NodeExecutor
	DeviceID string
}

func (t *NodeListCLIsTool) Name() string { return "node_list_clis" }
func (t *NodeListCLIsTool) Description() string {
	return "list coding CLIs installed on the paired node"
}
func (t *NodeListCLIsTool) Dangerous() bool { return false }
func (t *NodeListCLIsTool) Execute(ctx context.Context, _ map[string]any) (any, error) {
	f, err := t.Exec.Execute(ctx, t.DeviceID, protocol.HostComputerRequest{Method: protocol.MethodListLocalClis}, nil)
	if err != nil {
		return nil, err
	}
	return resultData(f), nil
}

// ---------- memory tools ----------

type MemoryReadTool struct {
	Store *memory.Store
	BotID string
}

func (t *MemoryReadTool) Name() string        { return "memory_read" }
func (t *MemoryReadTool) Description() string { return "read the agent's Markdown long-term memory" }
func (t *MemoryReadTool) Dangerous() bool     { return false }
func (t *MemoryReadTool) Execute(_ context.Context, _ map[string]any) (any, error) {
	e, err := t.Store.Read(t.BotID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"content": e.Content, "version": e.Version}, nil
}

type MemoryWriteTool struct {
	Store *memory.Store
	BotID string
}

func (t *MemoryWriteTool) Name() string { return "memory_write" }
func (t *MemoryWriteTool) Description() string {
	return "write/replace the agent's Markdown long-term memory (versioned, optimistic lock)"
}
func (t *MemoryWriteTool) Dangerous() bool { return false } // own namespace workspace edit
func (t *MemoryWriteTool) Execute(_ context.Context, args map[string]any) (any, error) {
	content, _ := args["content"].(string)
	expected, _ := args["expectedVersion"].(float64)
	e, err := t.Store.Write(t.BotID, content, "agent", int64(expected))
	if err != nil {
		return nil, err
	}
	return map[string]any{"version": e.Version}, nil
}

// ---------- node tool factory ----------

// NodeTools returns the tool catalog for a paired node device.
func NodeTools(exec NodeExecutor, deviceID string) []agent.Tool {
	return []agent.Tool{
		&NodeReadFileTool{Exec: exec, DeviceID: deviceID},
		&NodeExecuteTool{Exec: exec, DeviceID: deviceID},
		&NodeRunCLITool{Exec: exec, DeviceID: deviceID},
		&NodeEnvironmentTool{Exec: exec, DeviceID: deviceID},
		&NodeListCLIsTool{Exec: exec, DeviceID: deviceID},
	}
}

func toStrings(v any) []string {
	switch raw := v.(type) {
	case []any:
		out := make([]string, 0, len(raw))
		for _, item := range raw {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return raw
	case string:
		// 模型常把命令拍成单个字符串（如 {"argv":"echo hi"}）；按空白分词兜底
		if fields := strings.Fields(raw); len(fields) > 0 {
			return fields
		}
		return nil
	default:
		return nil
	}
}
