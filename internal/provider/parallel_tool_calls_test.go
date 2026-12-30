package provider

import (
	"encoding/json"
	"testing"

	"github.com/smallnest/pigo/internal/agentcore"
)

// testTools is a one-tool set: parallel_tool_calls is only legal alongside
// tools, so every positive case needs at least one.
func testTools() []agentcore.AgentTool {
	return []agentcore.AgentTool{
		fakeTool{name: "bash", desc: "run a command", schema: json.RawMessage(`{"type":"object"}`)},
	}
}

func TestSupportsParallelToolCalls(t *testing.T) {
	tests := []struct {
		model string
		want  bool
	}{
		{model: "gpt-4o", want: true},
		{model: "gpt-4o-mini", want: true},
		{model: "gpt-4.1", want: true},
		{model: "gpt-5", want: true},
		{model: "openai/gpt-5-mini", want: true},
		{model: "azure/o3-mini", want: true},
		{model: "o4-mini", want: true},
		{model: "deepseek-chat", want: false},
		{model: "claude-sonnet-4-6", want: false},
		{model: "o1", want: false},
		{model: "gpt-4", want: false},
	}
	for _, tt := range tests {
		if got := SupportsParallelToolCalls(tt.model); got != tt.want {
			t.Errorf("SupportsParallelToolCalls(%q) = %v, want %v", tt.model, got, tt.want)
		}
	}
}

func TestOpenAIRequestParallelToolCalls(t *testing.T) {
	tests := []struct {
		name      string
		model     string
		tools     []agentcore.AgentTool
		wantField bool
	}{
		{name: "supported model with tools", model: "gpt-4o", tools: testTools(), wantField: true},
		{name: "reasoning model with tools", model: "openai/gpt-5", tools: testTools(), wantField: true},
		{name: "supported model without tools", model: "gpt-4o", tools: nil, wantField: false},
		{name: "unsupported model with tools", model: "deepseek-chat", tools: testTools(), wantField: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bodyBytes, err := encodeOpenAIRequest(CompletionRequest{
				Model:   tt.model,
				Context: LlmContext{Tools: tt.tools},
			})
			if err != nil {
				t.Fatalf("encodeOpenAIRequest: %v", err)
			}
			body := decodeBody(t, bodyBytes)
			got, ok := body["parallel_tool_calls"]
			if !tt.wantField {
				if ok {
					t.Fatalf("parallel_tool_calls = %v, want field omitted; body=%v", got, body)
				}
				return
			}
			if got != true {
				t.Fatalf("parallel_tool_calls = %v, want true; body=%v", got, body)
			}
		})
	}
}

func TestResponsesRequestParallelToolCalls(t *testing.T) {
	tests := []struct {
		name      string
		model     string
		tools     []agentcore.AgentTool
		wantField bool
	}{
		{name: "supported model with tools", model: "gpt-5", tools: testTools(), wantField: true},
		{name: "supported model without tools", model: "gpt-5", tools: nil, wantField: false},
		{name: "unsupported model with tools", model: "deepseek-chat", tools: testTools(), wantField: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			params := buildResponsesParams(CompletionRequest{
				Model:   tt.model,
				Context: LlmContext{Tools: tt.tools},
			})
			bodyBytes, err := json.Marshal(params)
			if err != nil {
				t.Fatalf("marshal params: %v", err)
			}
			body := decodeBody(t, bodyBytes)
			got, ok := body["parallel_tool_calls"]
			if !tt.wantField {
				if ok {
					t.Fatalf("parallel_tool_calls = %v, want field omitted; body=%v", got, body)
				}
				return
			}
			if got != true {
				t.Fatalf("parallel_tool_calls = %v, want true; body=%v", got, body)
			}
		})
	}
}
