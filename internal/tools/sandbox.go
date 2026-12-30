package tools

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/Gosling-Dong/lafaking/internal/sandbox"
)

// SandboxPool provisions one persistent sandbox computer per agent (per-agent
// isolation: dedicated instance + workspace namespace), reusing it across runs.
type SandboxPool struct {
	Provider sandbox.SandboxProvider
	mu       sync.Mutex
	refs     map[string]sandbox.ComputerRef
}

func NewSandboxPool(p sandbox.SandboxProvider) *SandboxPool {
	return &SandboxPool{Provider: p, refs: map[string]sandbox.ComputerRef{}}
}

func (p *SandboxPool) get(ctx context.Context, botID string) (sandbox.ComputerRef, error) {
	p.mu.Lock()
	if ref, ok := p.refs[botID]; ok {
		p.mu.Unlock()
		return ref, nil
	}
	p.mu.Unlock()
	actx := sandbox.AdapterContext{OperationID: "pool-provision-" + botID, TraceID: "pool-" + botID,
		SpaceID: "sp", UserID: "system", BotID: botID, Ctx: ctx}
	ref, err := p.Provider.Provision(sandbox.ProvisionRequest{BotID: botID, HomePath: "/workspace", Size: sandbox.SizeStandard}, actx)
	if err != nil {
		return ref, err
	}
	if err := p.Provider.Prepare(ref, actx); err != nil {
		return ref, err
	}
	p.mu.Lock()
	p.refs[botID] = ref
	p.mu.Unlock()
	return ref, nil
}

// Ref returns (provisioning on first call) the bot's isolated sandbox computer.
func (p *SandboxPool) Ref(ctx context.Context, botID string) (sandbox.ComputerRef, error) {
	return p.get(ctx, botID)
}

// SandboxExecuteTool runs commands inside the agent's own sandbox computer.
type SandboxExecuteTool struct {
	Pool  *SandboxPool
	BotID string
}

func (t *SandboxExecuteTool) Name() string { return "sandbox_execute" }
func (t *SandboxExecuteTool) Description() string {
	return "execute a command inside this agent's isolated cloud computer (security-guarded). args: {\"argv\": [\"echo\", \"hi\"]} — argv is an array of strings (argv[0] is the program)"
}
func (t *SandboxExecuteTool) Dangerous() bool { return false } // isolated per-agent instance; guard blocks escapes
func (t *SandboxExecuteTool) Execute(ctx context.Context, args map[string]any) (any, error) {
	argv := toStrings(args["argv"])
	if len(argv) == 0 {
		return nil, fmt.Errorf("argv is required")
	}
	ref, err := t.Pool.get(ctx, t.BotID)
	if err != nil {
		return nil, err
	}
	actx := sandbox.AdapterContext{OperationID: "run-" + t.BotID, TraceID: t.BotID, BotID: t.BotID, Ctx: ctx}
	out, err := t.Pool.Provider.Execute(ref, sandbox.CommandRequest{Argv: argv}, actx)
	if err != nil {
		return nil, err
	}
	var stdout strings.Builder
	code := -1
	for ev := range out {
		switch ev.Type {
		case "stdout", "stderr":
			stdout.WriteString(ev.Data)
		case "exit":
			code = ev.Code
		}
	}
	return map[string]any{"stream": stdout.String(), "exitCode": code}, nil
}
