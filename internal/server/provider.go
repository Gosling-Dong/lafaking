package server

import (
	"context"
	"os"
	"strings"

	"github.com/Gosling-Dong/lafaking/internal/agent"
)

func env(k string) string { return os.Getenv(k) }

// NewProvider returns the LLM backend. Keys empty => deterministic mock
// (whole system runs keyless; BYOK via LAFACING_LLM_* env).
func NewProvider(cfg Config) agent.Provider {
	if cfg.OpenAICompatAPIKey != "" && cfg.OpenAICompatBaseURL != "" {
		return &OpenAICompatProvider{cfg: cfg}
	}
	return &MockProvider{}
}

// MockProvider is a deterministic partner for demos and tests:
//   - "!<cmd>" inputs trigger a real node_execute tool call (approval flow demo)
//   - plain inputs answer from memory_read + echo
type MockProvider struct{ calls int }

func (p *MockProvider) Complete(_ context.Context, req agent.ChatRequest) (agent.ChatResponse, error) {
	p.calls++
	last := req.Messages[len(req.Messages)-1].Content
	switch {
	case p.calls == 1 && strings.HasPrefix(last, "!"):
		argv := strings.Fields(strings.TrimPrefix(last, "!"))
		return agent.ChatResponse{ToolCall: &agent.ToolCall{Name: "node_execute", Args: map[string]any{"argv": argv}},
			Usage: agent.Usage{InputTokens: 20, OutputTokens: 15}}, nil
	case strings.HasPrefix(last, "tool node_execute ->") || strings.HasPrefix(last, "tool error:"):
		return agent.ChatResponse{Text: "节点执行完成，输出见执行证据链。", Usage: agent.Usage{InputTokens: 20, OutputTokens: 30}}, nil
	case p.calls == 1:
		return agent.ChatResponse{ToolCall: &agent.ToolCall{Name: "memory_read"}, Usage: agent.Usage{InputTokens: 15, OutputTokens: 10}}, nil
	default:
		return agent.ChatResponse{Text: "收到（mock 伙伴）：已核对长期记忆并处理任务 —— " + summarize(last),
			Usage: agent.Usage{InputTokens: 20, OutputTokens: 25}}, nil
	}
}

func summarize(content string) string {
	if len(content) > 80 {
		return content[:80] + "…"
	}
	return content
}

// OpenAICompatProvider is a minimal /chat/completions client (tool calling
// arrives in P1; P0 uses mock for full-loop testing without keys).
type OpenAICompatProvider struct{ cfg Config }

func (p *OpenAICompatProvider) Complete(_ context.Context, req agent.ChatRequest) (agent.ChatResponse, error) {
	// Placeholder: wire HTTP call in P1. Failing closed avoids silently
	// pretending to call a real LLM without a wired transport.
	return agent.ChatResponse{}, errLLMNotWired
}
