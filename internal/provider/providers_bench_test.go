package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/smallnest/pigo/internal/agentcore"
)

type benchmarkTool struct {
	name string
}

func (t benchmarkTool) Name() string {
	return t.name
}

func (t benchmarkTool) Description() string {
	return "benchmark tool"
}

func (t benchmarkTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`)
}

func (t benchmarkTool) ExecutionMode() agentcore.ToolExecutionMode {
	return agentcore.ToolExecutionSequential
}

func (t benchmarkTool) Execute(_ context.Context, _ string, _ json.RawMessage, _ agentcore.ToolUpdateFunc) (agentcore.AgentToolResult, error) {
	return agentcore.AgentToolResult{}, nil
}

func benchmarkCompletionRequest(messageCount, toolCount int) CompletionRequest {
	messages := make(agentcore.MessageList, 0, messageCount)
	for i := 0; i < messageCount; i++ {
		messages = append(messages, agentcore.UserMessage{
			Content: agentcore.ContentList{
				agentcore.TextContent{Text: fmt.Sprintf("message %d: inspect the repository and summarize the relevant implementation details", i)},
			},
		})
	}
	tools := make([]agentcore.AgentTool, 0, toolCount)
	for i := 0; i < toolCount; i++ {
		tools = append(tools, benchmarkTool{name: fmt.Sprintf("tool_%d", i)})
	}
	return CompletionRequest{
		Model: "benchmark-model",
		Context: LlmContext{
			SystemPrompt: "You are a coding agent. Keep the answer concise and use tools when needed.",
			Messages:     messages,
			Tools:        tools,
		},
	}
}

func BenchmarkEncodeOpenAIRequest(b *testing.B) {
	req := benchmarkCompletionRequest(40, 12)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := encodeOpenAIRequest(req); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkEncodeAnthropicRequest(b *testing.B) {
	req := benchmarkCompletionRequest(40, 12)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := encodeAnthropicRequest(req, nil); err != nil {
			b.Fatal(err)
		}
	}
}
