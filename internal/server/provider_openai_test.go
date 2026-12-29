package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Gosling-Dong/lafaking/internal/agent"
)

func TestOpenAICompatProviderRequestShape(t *testing.T) {
	var gotPath, gotAuth, gotModel string
	var gotTools []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		var req oaRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		gotModel = req.Model
		for _, tl := range req.Tools {
			gotTools = append(gotTools, tl.Function.Name)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{"content": "好的"},
			}},
			"usage": map[string]any{"prompt_tokens": 11, "completion_tokens": 7},
		})
	}))
	defer ts.Close()

	p := &OpenAICompatProvider{cfg: Config{OpenAICompatBaseURL: ts.URL, OpenAICompatAPIKey: "sk-test", OpenAICompatModel: "deepseek-chat"}}
	res, err := p.Complete(context.Background(), agent.ChatRequest{
		System:   "sys",
		Messages: []agent.Message{{Role: agent.RoleUser, Content: "hi"}},
		Tools:    []agent.ToolDef{{Name: "echo"}, {Name: "memory_read"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/chat/completions" || gotAuth != "Bearer sk-test" {
		t.Fatalf("path=%s auth=%s", gotPath, gotAuth)
	}
	if gotModel != "deepseek-chat" {
		t.Fatalf("model=%s", gotModel)
	}
	if len(gotTools) != 2 || gotTools[0] != "echo" {
		t.Fatalf("tools=%v", gotTools)
	}
	if res.Text != "好的" || res.Usage.InputTokens != 11 || res.Usage.OutputTokens != 7 {
		t.Fatalf("res=%+v", res)
	}
}

func TestOpenAICompatProviderToolCallParse(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{
					"content": "",
					"tool_calls": []map[string]any{{
						"function": map[string]any{"name": "node_execute", "arguments": `{"argv":["ls","-la"]}`},
					}},
				},
			}},
		})
	}))
	defer ts.Close()
	p := &OpenAICompatProvider{cfg: Config{OpenAICompatBaseURL: ts.URL, OpenAICompatAPIKey: "k"}}
	res, err := p.Complete(context.Background(), agent.ChatRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if res.ToolCall == nil || res.ToolCall.Name != "node_execute" || len(res.ToolCall.Args["argv"].([]any)) != 2 {
		t.Fatalf("toolcall: %+v", res.ToolCall)
	}
}

func TestOpenAICompatProviderErrors(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer ts.Close()
	p := &OpenAICompatProvider{cfg: Config{OpenAICompatBaseURL: ts.URL, OpenAICompatAPIKey: "k"}}
	if _, err := p.Complete(context.Background(), agent.ChatRequest{}); err == nil {
		t.Fatal("non-200 must error")
	}
	// no choices
	ts2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{}})
	}))
	defer ts2.Close()
	p2 := &OpenAICompatProvider{cfg: Config{OpenAICompatBaseURL: ts2.URL, OpenAICompatAPIKey: "k"}}
	if _, err := p2.Complete(context.Background(), agent.ChatRequest{}); err == nil {
		t.Fatal("empty choices must error")
	}
}

// TestLoopUsesRealProviderWithFakeLLM：端到端——Loop 用 OpenAICompatProvider 打假 LLM，
// 验证模型返回的工具调用能驱动真实工具执行。
func TestLoopUsesRealProviderWithFakeLLM(t *testing.T) {
	calls := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{
				"message": map[string]any{"tool_calls": []map[string]any{{"function": map[string]any{
					"name": "echo", "arguments": `{"text":"from-llm"}`}}}},
			}}, "usage": map[string]any{"prompt_tokens": 5, "completion_tokens": 5}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{
			"message": map[string]any{"content": "done"}}}})
	}))
	defer ts.Close()
	p := &OpenAICompatProvider{cfg: Config{OpenAICompatBaseURL: ts.URL, OpenAICompatAPIKey: "k"}}
	l := agent.NewLoop(p, []agent.Tool{echoAgentTool{}})
	res, err := l.Run(context.Background(), nil, "hi")
	if err != nil || res.Output != "done" || calls != 2 {
		t.Fatalf("err=%v out=%q calls=%d", err, res.Output, calls)
	}
}

type echoAgentTool struct{}

func (echoAgentTool) Name() string        { return "echo" }
func (echoAgentTool) Description() string { return "echo" }
func (echoAgentTool) Dangerous() bool     { return false }
func (echoAgentTool) Execute(_ context.Context, args map[string]any) (any, error) {
	if s, ok := args["text"].(string); ok {
		return s, nil
	}
	return "", nil
}
