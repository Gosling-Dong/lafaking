package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Gosling-Dong/lafaking/internal/agent"
)

// OpenAICompatProvider talks to any /chat/completions-compatible endpoint
// (OpenAI, DeepSeek, MaaS gateways...). Key 来自 BYOK 配置（LAFACING_LLM_*），
// 留空时 NewProvider 仍回退 mock。
type OpenAICompatProvider struct {
	cfg   Config
	httpc *http.Client
}

func (p *OpenAICompatProvider) client() *http.Client {
	if p.httpc != nil {
		return p.httpc
	}
	return &http.Client{Timeout: 120 * time.Second}
}

type oaMessage struct {
	Role       string `json:"role"`
	Content    string `json:"content"`
	ToolCallID string `json:"tool_call_id,omitempty"`
}

type oaTool struct {
	Type     string         `json:"type"`
	Function oaToolFunction `json:"function"`
}

type oaToolFunction struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type oaRequest struct {
	Model       string      `json:"model"`
	Messages    []oaMessage `json:"messages"`
	Tools       []oaTool    `json:"tools,omitempty"`
	MaxTokens   int64       `json:"max_tokens,omitempty"`
	Temperature *float64    `json:"temperature,omitempty"`
}

type oaResponse struct {
	Choices []struct {
		Message struct {
			Content   string `json:"content"`
			ToolCalls []struct {
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int64 `json:"prompt_tokens"`
		CompletionTokens int64 `json:"completion_tokens"`
	} `json:"usage"`
}

func (p *OpenAICompatProvider) Complete(ctx context.Context, req agent.ChatRequest) (agent.ChatResponse, error) {
	model := p.cfg.OpenAICompatModel
	if model == "" {
		model = "gpt-4o-mini"
	}
	or := oaRequest{Model: model, MaxTokens: req.MaxTokens, Messages: []oaMessage{{Role: "system", Content: req.System}}}
	for _, m := range req.Messages {
		role := string(m.Role)
		or.Messages = append(or.Messages, oaMessage{Role: role, Content: m.Content})
	}
	for _, t := range req.Tools {
		or.Tools = append(or.Tools, oaTool{Type: "function", Function: oaToolFunction{Name: t.Name, Description: t.Description}})
	}
	body, err := json.Marshal(or)
	if err != nil {
		return agent.ChatResponse{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost,
		strings.TrimRight(p.cfg.OpenAICompatBaseURL, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return agent.ChatResponse{}, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+p.cfg.OpenAICompatAPIKey)
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := p.client().Do(httpReq)
	if err != nil {
		return agent.ChatResponse{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return agent.ChatResponse{}, fmt.Errorf("llm endpoint %d", resp.StatusCode)
	}
	var out oaResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return agent.ChatResponse{}, err
	}
	if len(out.Choices) == 0 {
		return agent.ChatResponse{}, fmt.Errorf("llm endpoint returned no choices")
	}
	msg := out.Choices[0].Message
	res := agent.ChatResponse{
		Text:  msg.Content,
		Usage: agent.Usage{InputTokens: out.Usage.PromptTokens, OutputTokens: out.Usage.CompletionTokens},
	}
	if len(msg.ToolCalls) > 0 {
		tc := msg.ToolCalls[0]
		args := map[string]any{}
		if tc.Function.Arguments != "" {
			_ = json.Unmarshal([]byte(tc.Function.Arguments), &args)
		}
		res.ToolCall = &agent.ToolCall{Name: tc.Function.Name, Args: args}
	}
	return res, nil
}
