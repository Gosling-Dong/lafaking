// Package agent implements the lafaking agent loop: a semantics port of the
// Mosen harness ideas (streaming tool dispatch, transient micro-retry,
// thrashing guard, budget breaker) with a pluggable LLM provider.
// Default provider is a deterministic mock so the whole system runs without
// API keys (BYOK via env in server assembly).
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// ---------- LLM provider ----------

type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

type Message struct {
	Role    Role   `json:"role"`
	Content string `json:"content"`
}

type ToolCall struct {
	Name string         `json:"name"`
	Args map[string]any `json:"args,omitempty"`
}

type Usage struct {
	InputTokens  int64 `json:"inputTokens"`
	OutputTokens int64 `json:"outputTokens"`
}

func (u Usage) Total() int64 { return u.InputTokens + u.OutputTokens }

type ChatRequest struct {
	System    string
	Messages  []Message
	MaxTokens int64
	// Tools is the catalog exposed to the provider (OpenAI-style function defs).
	Tools []ToolDef
}

// ToolDef is the provider-facing tool descriptor.
type ToolDef struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type ChatResponse struct {
	Text     string
	ToolCall *ToolCall
	Usage    Usage
}

type Provider interface {
	Complete(ctx context.Context, req ChatRequest) (ChatResponse, error)
}

// ---------- tools ----------

type Tool interface {
	Name() string
	Description() string
	// Dangerous marks tools that must pass the approval state machine (Ask).
	Dangerous() bool
	Execute(ctx context.Context, args map[string]any) (any, error)
}

// ---------- budget ----------

type Budget struct {
	MaxTokens    int64
	MaxCostUSD   float64
	MaxToolCalls int
	MaxWall      time.Duration
	MaxRepeat    int // consecutive identical tool+args before thrash breaker
}

func DefaultBudget() Budget {
	return Budget{MaxTokens: 200_000, MaxCostUSD: 2.0, MaxToolCalls: 50, MaxWall: 10 * time.Minute, MaxRepeat: 5}
}

var (
	ErrBudgetTokens   = errors.New("budget exceeded: tokens")
	ErrBudgetCost     = errors.New("budget exceeded: cost")
	ErrBudgetToolCall = errors.New("budget exceeded: tool calls")
	ErrBudgetWall     = errors.New("budget exceeded: wall clock")
	ErrThrashing      = errors.New("agent thrashing guard tripped")
)

// Step is the durable execution trace (证据链).
type Step struct {
	Seq      int            `json:"seq"`
	Kind     string         `json:"kind"` // llm | tool | approval | error
	Text     string         `json:"text,omitempty"`
	Tool     string         `json:"tool,omitempty"`
	Args     map[string]any `json:"args,omitempty"`
	Result   any            `json:"result,omitempty"`
	Err      string         `json:"err,omitempty"`
	Usage    Usage          `json:"usage,omitempty"`
	At       time.Time      `json:"at"`
	Duration time.Duration  `json:"duration,omitempty"`
}

type RunResult struct {
	Output     string
	Steps      []Step
	Usage      Usage
	CostUSD    float64
	StopReason string // completed | budget | thrashing | error
}

// Loop wires provider + tools + budget into the conversation loop.
type Loop struct {
	Provider Provider
	Tools    map[string]Tool
	System   string
	Budget   Budget

	// InputUSD / OutputUSD per 1M tokens, for cost accounting.
	InputUSDPerM, OutputUSDPerM float64
}

type Option func(*Loop)

func WithBudget(b Budget) Option { return func(l *Loop) { l.Budget = b } }
func WithSystem(s string) Option { return func(l *Loop) { l.System = s } }
func WithPricing(in, out float64) Option {
	return func(l *Loop) { l.InputUSDPerM, l.OutputUSDPerM = in, out }
}

func NewLoop(p Provider, tools []Tool, opts ...Option) *Loop {
	l := &Loop{Provider: p, Tools: map[string]Tool{}, Budget: DefaultBudget(), System: "You are a lafaking persistent AI partner."}
	for _, t := range tools {
		l.Tools[t.Name()] = t
	}
	for _, o := range opts {
		o(l)
	}
	return l
}

// PreToolHook allows the orchestrator to gate tool execution (approval Ask).
// Return an error to block; return (approvalID, nil) when an approval card was raised.
type PreToolHook func(ctx context.Context, call ToolCall) (approvalID string, err error)

// Run executes one user turn to completion.
func (l *Loop) Run(ctx context.Context, preTool PreToolHook, input string) (*RunResult, error) {
	start := time.Now()
	res := &RunResult{}
	var msgs []Message
	msgs = append(msgs, Message{Role: RoleUser, Content: input})

	var lastRepeatKey string
	repeatCount := 0

	for {
		if err := ctx.Err(); err != nil {
			res.StopReason = "error"
			return res, err
		}
		if res.Usage.Total() > l.Budget.MaxTokens {
			res.StopReason = "budget"
			return res, ErrBudgetTokens
		}
		if res.CostUSD > l.Budget.MaxCostUSD {
			res.StopReason = "budget"
			return res, ErrBudgetCost
		}
		if time.Since(start) > l.Budget.MaxWall {
			res.StopReason = "budget"
			return res, ErrBudgetWall
		}

		resp, err := l.Provider.Complete(ctx, ChatRequest{System: l.System, Messages: msgs, MaxTokens: 4096, Tools: l.toolDefs()})
		if err != nil {
			// transient micro-retry (one shot, mirroring harness semantics)
			resp, err = l.Provider.Complete(ctx, ChatRequest{System: l.System, Messages: msgs, MaxTokens: 4096, Tools: l.toolDefs()})
			if err != nil {
				res.StopReason = "error"
				res.Steps = append(res.Steps, Step{Kind: "error", Err: err.Error(), At: time.Now()})
				return res, err
			}
		}
		res.Usage.InputTokens += resp.Usage.InputTokens
		res.Usage.OutputTokens += resp.Usage.OutputTokens
		res.CostUSD += float64(resp.Usage.InputTokens)/1e6*l.InputUSDPerM +
			float64(resp.Usage.OutputTokens)/1e6*l.OutputUSDPerM
		if res.Usage.Total() > l.Budget.MaxTokens {
			res.StopReason = "budget"
			return res, ErrBudgetTokens
		}
		if res.CostUSD > l.Budget.MaxCostUSD {
			res.StopReason = "budget"
			return res, ErrBudgetCost
		}

		if resp.ToolCall == nil {
			// final answer: no further provider turns, so no need to extend msgs
			res.Output = resp.Text
			res.Steps = append(res.Steps, Step{Kind: "llm", Text: resp.Text, Usage: resp.Usage, At: time.Now()})
			res.StopReason = "completed"
			return res, nil
		}

		call := *resp.ToolCall
		res.Steps = append(res.Steps, Step{Kind: "llm", Text: resp.Text, Usage: resp.Usage, At: time.Now()})

		// thrashing guard: identical tool+args repeatedly
		key := call.Name + "|" + mustJSON(call.Args)
		if key == lastRepeatKey {
			repeatCount++
		} else {
			repeatCount = 1
			lastRepeatKey = key
		}
		if repeatCount >= l.Budget.MaxRepeat {
			res.StopReason = "thrashing"
			return res, fmt.Errorf("%w: %s x%d", ErrThrashing, key, repeatCount)
		}

		toolCount := 0
		for _, s := range res.Steps {
			if s.Kind == "tool" {
				toolCount++
			}
		}
		if toolCount >= l.Budget.MaxToolCalls {
			res.StopReason = "budget"
			return res, ErrBudgetToolCall
		}

		// approval gate
		if preTool != nil {
			aprID, err := preTool(ctx, call)
			if err != nil {
				res.Steps = append(res.Steps, Step{Kind: "approval", Tool: call.Name, Err: err.Error(), At: time.Now()})
				res.StopReason = "error"
				return res, err
			}
			if aprID != "" {
				res.Steps = append(res.Steps, Step{Kind: "approval", Tool: call.Name, Result: aprID, At: time.Now()})
			}
		}

		tool, ok := l.Tools[call.Name]
		st := Step{Kind: "tool", Tool: call.Name, Args: call.Args, At: time.Now()}
		if !ok {
			st.Err = "unknown tool: " + call.Name
			res.Steps = append(res.Steps, st)
			msgs = append(msgs, Message{Role: RoleAssistant, Content: "tool " + call.Name + " not found"})
			continue
		}
		t0 := time.Now()
		out, err := tool.Execute(ctx, call.Args)
		st.Duration = time.Since(t0)
		if err != nil {
			st.Err = err.Error()
			res.Steps = append(res.Steps, st)
			msgs = append(msgs, Message{Role: RoleTool, Content: "tool error: " + err.Error()})
			continue
		}
		st.Result = out
		res.Steps = append(res.Steps, st)
		msgs = append(msgs, Message{Role: RoleAssistant, Content: "tool " + call.Name + " -> " + mustJSON(out)})
	}
}

func mustJSON(v any) string {
	if v == nil {
		return "null"
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(b)
}

func (l *Loop) toolDefs() []ToolDef {
	defs := make([]ToolDef, 0, len(l.Tools))
	for _, t := range l.Tools {
		defs = append(defs, ToolDef{Name: t.Name(), Description: t.Description()})
	}
	sort.Slice(defs, func(i, j int) bool { return defs[i].Name < defs[j].Name })
	return defs
}

// ToolCatalog renders the tool list for prompts (sorted for cache friendliness).
func (l *Loop) ToolCatalog() string {
	names := make([]string, 0, len(l.Tools))
	for n := range l.Tools {
		names = append(names, n)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, n := range names {
		t := l.Tools[n]
		danger := ""
		if t.Dangerous() {
			danger = " [requires approval]"
		}
		fmt.Fprintf(&b, "- %s%s: %s\n", n, danger, t.Description())
	}
	return b.String()
}
