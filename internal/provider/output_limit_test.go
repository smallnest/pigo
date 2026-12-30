package provider

import (
	"encoding/json"
	"testing"

	"github.com/smallnest/pigo/internal/agentcore"
)

func TestOpenAIRequestMaxOutputTokens(t *testing.T) {
	tests := []struct {
		model string
		field string
	}{
		{model: "deepseek-chat", field: "max_tokens"},
		{model: "openai/o3-mini", field: "max_completion_tokens"},
		{model: "gpt-5", field: "max_completion_tokens"},
	}
	for _, tt := range tests {
		t.Run(tt.model, func(t *testing.T) {
			req := CompletionRequest{
				Model:  tt.model,
				Config: StreamConfig{Extra: map[string]any{"max_tokens": 512}},
			}
			bodyBytes, err := encodeOpenAIRequest(req)
			if err != nil {
				t.Fatalf("encodeOpenAIRequest: %v", err)
			}
			body := decodeBody(t, bodyBytes)
			if got := body[tt.field]; got != float64(512) {
				t.Fatalf("%s = %v, want 512; body=%v", tt.field, got, body)
			}
			if tt.field == "max_completion_tokens" {
				if _, ok := body["max_tokens"]; ok {
					t.Fatalf("reasoning model must not send legacy max_tokens: %v", body)
				}
			}
		})
	}

	bodyBytes, err := encodeOpenAIRequest(CompletionRequest{Model: "deepseek-chat"})
	if err != nil {
		t.Fatalf("encodeOpenAIRequest without limit: %v", err)
	}
	if body := decodeBody(t, bodyBytes); body["max_tokens"] != nil || body["max_completion_tokens"] != nil {
		t.Fatalf("unset max output should not send a token limit: %v", body)
	}
}

func TestResponsesRequestMaxOutputTokens(t *testing.T) {
	req := CompletionRequest{
		Model:  "gpt-5",
		Config: StreamConfig{Extra: map[string]any{"max_tokens": 512}},
	}
	params := buildResponsesParams(req)
	if !params.MaxOutputTokens.Valid() || params.MaxOutputTokens.Value != 512 {
		t.Fatalf("MaxOutputTokens = %+v, want 512", params.MaxOutputTokens)
	}
	bodyBytes, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	body := decodeBody(t, bodyBytes)
	if got := body["max_output_tokens"]; got != float64(512) {
		t.Fatalf("max_output_tokens = %v, want 512; body=%v", got, body)
	}
}

func TestAnthropicRecapCapStaysAtLimitWithThinkingOff(t *testing.T) {
	req := CompletionRequest{
		Model: "claude-x",
		Config: StreamConfig{
			ThinkingLevel: agentcore.ThinkingOff,
			Extra:         map[string]any{"max_tokens": 512},
		},
	}
	bodyBytes, err := encodeAnthropicRequest(req, nil)
	if err != nil {
		t.Fatalf("encodeAnthropicRequest: %v", err)
	}
	body := decodeBody(t, bodyBytes)
	if got := body["max_tokens"]; got != float64(512) {
		t.Fatalf("max_tokens = %v, want 512", got)
	}
	if _, ok := body["thinking"]; ok {
		t.Fatalf("thinking will lift the cap and must stay off: %v", body)
	}
}

func TestReasoningModel(t *testing.T) {
	tests := []struct {
		model string
		want  bool
	}{
		{model: "o1", want: true},
		{model: "o3-mini", want: true},
		{model: "openai/o4-mini", want: true},
		{model: "gpt-5", want: true},
		{model: "azure/gpt-5-mini", want: true},
		{model: "deepseek-chat", want: false},
		{model: "claude-sonnet-4-6", want: false},
		{model: "gpt-4o", want: false},
	}
	for _, tt := range tests {
		if got := ReasoningModel(tt.model); got != tt.want {
			t.Errorf("ReasoningModel(%q) = %v, want %v", tt.model, got, tt.want)
		}
	}
}
