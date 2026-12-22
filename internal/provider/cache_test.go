package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/smallnest/pigo/internal/agentcore"
)

// TestOpenAIDecoderReadsCachedTokens verifies prompt_tokens_details.cached_tokens
// lands in Usage.CacheReadTokens while InputTokens stays the full prompt.
func TestOpenAIDecoderReadsCachedTokens(t *testing.T) {
	body := `data: {"id":"c1","model":"gpt-4o","choices":[{"delta":{"content":"hi"}}]}

data: {"id":"c1","model":"gpt-4o","choices":[{"delta":{},"finish_reason":"stop"}]}

data: {"choices":[],"usage":{"prompt_tokens":100,"completion_tokens":7,"prompt_tokens_details":{"cached_tokens":80}}}

data: [DONE]

`
	_, final := feedSSE(t, NewOpenAIDecoder(), body)
	if final.Usage == nil {
		t.Fatal("usage missing")
	}
	if final.Usage.InputTokens != 100 || final.Usage.OutputTokens != 7 || final.Usage.CacheReadTokens != 80 {
		t.Errorf("usage = %+v, want input=100 output=7 cacheRead=80", *final.Usage)
	}
}

// TestOpenAIDecoderDeepSeekCacheHit verifies the DeepSeek alias
// prompt_cache_hit_tokens is read when cached_tokens is absent.
func TestOpenAIDecoderDeepSeekCacheHit(t *testing.T) {
	body := `data: {"id":"c1","model":"deepseek-chat","choices":[{"delta":{"content":"hi"}}]}

data: {"id":"c1","model":"deepseek-chat","choices":[{"delta":{},"finish_reason":"stop"}]}

data: {"choices":[],"usage":{"prompt_tokens":100,"completion_tokens":7,"prompt_cache_hit_tokens":64}}

data: [DONE]

`
	_, final := feedSSE(t, NewOpenAIDecoder(), body)
	if final.Usage == nil || final.Usage.CacheReadTokens != 64 {
		t.Errorf("usage = %+v, want cacheRead=64", final.Usage)
	}
}

// TestAnthropicDecoderReadsCacheUsage verifies cache_read/creation tokens
// reported in message_start are carried into Usage and folded into InputTokens
// as the total prompt cost.
func TestAnthropicDecoderReadsCacheUsage(t *testing.T) {
	body := `event: message_start
data: {"type":"message_start","message":{"id":"msg_1","model":"claude-opus-4-8","usage":{"input_tokens":12,"output_tokens":1,"cache_read_input_tokens":400,"cache_creation_input_tokens":50}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":9}}

event: message_stop
data: {"type":"message_stop"}

`
	_, final := feedSSE(t, NewAnthropicDecoder(), body)
	if final.Usage == nil {
		t.Fatal("usage missing")
	}
	u := *final.Usage
	if u.InputTokens != 462 || u.OutputTokens != 9 || u.CacheReadTokens != 400 || u.CacheWriteTokens != 50 {
		t.Errorf("usage = %+v, want input=462 (12 uncached + 400 cache_read + 50 cache_write) output=9 cacheRead=400 cacheWrite=50", u)
	}
}

// TestEncodeAnthropicRequestMarksCacheBreakpoints verifies system, last tool,
// and last message carry cache_control ephemeral (at most 3 of the 4 allowed).
func TestEncodeAnthropicRequestMarksCacheBreakpoints(t *testing.T) {
	req := CompletionRequest{
		Model: "claude-opus-4-8",
		Context: LlmContext{
			SystemPrompt: "you are helpful",
			Tools: []agentcore.AgentTool{
				fakeTool{name: "a", desc: "first", schema: json.RawMessage(`{"type":"object"}`)},
				fakeTool{name: "b", desc: "second", schema: json.RawMessage(`{"type":"object"}`)},
			},
			Messages: []agentcore.Message{
				userMsg("hello"),
			},
		},
	}
	body, err := encodeAnthropicRequest(req, nil)
	if err != nil {
		t.Fatalf("encodeAnthropicRequest: %v", err)
	}
	var decoded struct {
		System   []map[string]any `json:"system"`
		Tools    []map[string]any `json:"tools"`
		Messages []struct {
			Content []map[string]any `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(decoded.System) != 1 || decoded.System[0]["cache_control"] == nil {
		t.Errorf("system = %#v, want one block with cache_control", decoded.System)
	}
	if len(decoded.Tools) != 2 || decoded.Tools[1]["cache_control"] == nil {
		t.Errorf("last tool should carry cache_control: %#v", decoded.Tools)
	}
	if decoded.Tools[0]["cache_control"] != nil {
		t.Errorf("first tool must not carry cache_control: %#v", decoded.Tools[0])
	}
	last := decoded.Messages[len(decoded.Messages)-1].Content
	if len(last) == 0 || last[len(last)-1]["cache_control"] == nil {
		t.Errorf("last message block should carry cache_control: %#v", last)
	}
}

// TestEncodeOpenAIRequestSetsPromptCacheKey verifies Extra["prompt_cache_key"]
// reaches the wire as prompt_cache_key; unset omits the field.
func TestEncodeOpenAIRequestSetsPromptCacheKey(t *testing.T) {
	req := CompletionRequest{Model: "gpt-4o"}
	body, _ := encodeOpenAIRequest(req)
	var m map[string]any
	_ = json.Unmarshal(body, &m)
	if _, ok := m["prompt_cache_key"]; ok {
		t.Errorf("prompt_cache_key must be omitted when unset: %s", body)
	}

	req.Config.Extra = map[string]any{"prompt_cache_key": "sess-123"}
	body, _ = encodeOpenAIRequest(req)
	m = nil
	_ = json.Unmarshal(body, &m)
	if m["prompt_cache_key"] != "sess-123" {
		t.Errorf("prompt_cache_key = %v, want sess-123", m["prompt_cache_key"])
	}
}

// TestBuildResponsesParamsSetsPromptCacheKey verifies the Responses request
// carries prompt_cache_key from Extra.
func TestBuildResponsesParamsSetsPromptCacheKey(t *testing.T) {
	req := CompletionRequest{
		Model:  "gpt-5",
		Config: StreamConfig{Extra: map[string]any{"prompt_cache_key": "sess-9"}},
	}
	params := buildResponsesParams(req)
	if params.PromptCacheKey.Value != "sess-9" {
		t.Errorf("PromptCacheKey = %q, want sess-9", params.PromptCacheKey.Value)
	}
}

// TestResponsesMapResponseReadsCachedTokens verifies input_tokens_details.cached_tokens
// maps into Usage.CacheReadTokens on the completed response.
func TestResponsesMapResponseReadsCachedTokens(t *testing.T) {
	frame := `{"type":"response.completed","sequence_number":99,"response":{` +
		`"id":"resp_1","model":"gpt-5",` +
		`"output":[{"type":"message","role":"assistant","status":"completed",` +
		`"content":[{"type":"output_text","text":"hi"}]}],` +
		`"usage":{"input_tokens":100,"output_tokens":7,` +
		`"input_tokens_details":{"cached_tokens":72},"output_tokens_details":{"reasoning_tokens":0}}}}`
	d := newResponsesTestDriver("http://example.invalid", roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return sseResponse(frame), nil
	}))
	stream, err := d.StreamCompletion(context.Background(), CompletionRequest{Model: "gpt-5", Config: StreamConfig{APIKey: "test"}})
	if err != nil {
		t.Fatalf("StreamCompletion: %v", err)
	}
	msg := drain(t, stream)
	if msg.Usage == nil || msg.Usage.InputTokens != 100 || msg.Usage.OutputTokens != 7 || msg.Usage.CacheReadTokens != 72 {
		t.Errorf("usage = %+v, want input=100 output=7 cacheRead=72", msg.Usage)
	}
}
