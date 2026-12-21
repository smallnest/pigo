package runtime

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/agenttool"
	"github.com/smallnest/pigo/internal/provider"
)

type benchmarkEchoTool struct{}

func (benchmarkEchoTool) Name() string        { return "echo" }
func (benchmarkEchoTool) Description() string { return "benchmark echo tool" }
func (benchmarkEchoTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"value":{"type":"string"}}}`)
}
func (benchmarkEchoTool) ExecutionMode() agentcore.ToolExecutionMode {
	return agentcore.ToolExecutionParallel
}
func (benchmarkEchoTool) Execute(_ context.Context, _ string, args json.RawMessage, _ agentcore.ToolUpdateFunc) (agentcore.AgentToolResult, error) {
	return agentcore.AgentToolResult{
		Content: agentcore.ContentList{agentcore.NewTextContent(string(args))},
	}, nil
}

func benchmarkToolStream(toolCalls int) provider.StreamFn {
	return func(ctx context.Context, _ string, llm provider.LlmContext, _ provider.StreamConfig) (*provider.AssistantMessageEventStream, error) {
		turn := 0
		for _, msg := range llm.Messages {
			if assistant, ok := msg.(agentcore.AssistantMessage); ok && len(assistant.ToolCalls()) > 0 {
				turn++
			}
		}
		s := provider.NewAssistantMessageEventStream(0)
		go func() {
			if turn < toolCalls {
				call := agentcore.NewToolCallContent(
					"call-"+string(rune('a'+turn)),
					"echo",
					json.RawMessage(`{"value":"benchmark payload with enough text to exercise encoding"}`),
				)
				partial := agentcore.AssistantMessage{
					RoleField: agentcore.RoleAssistant,
					Content:   agentcore.ContentList{call},
				}
				_ = s.Emit(ctx, provider.StreamStartEvent{Partial: agentcore.AssistantMessage{RoleField: agentcore.RoleAssistant}})
				_ = s.Emit(ctx, provider.StreamToolCallEvent{Partial: partial})
				final := partial
				final.StopReason = agentcore.StopReasonToolUse
				_ = s.Emit(ctx, provider.StreamDoneEvent{Message: final})
			} else {
				partial := agentcore.AssistantMessage{RoleField: agentcore.RoleAssistant}
				withText := partial
				withText.Content = agentcore.ContentList{agentcore.NewTextContent("benchmark response with several words to render")}
				_ = s.Emit(ctx, provider.StreamStartEvent{Partial: partial})
				_ = s.Emit(ctx, provider.StreamTextEvent{Partial: withText})
				final := withText
				final.StopReason = agentcore.StopReasonEndTurn
				_ = s.Emit(ctx, provider.StreamDoneEvent{Message: final})
			}
			s.Close()
		}()
		return s, nil
	}
}

func benchmarkLoopConfig(stream provider.StreamFn, tools ...agentcore.AgentTool) RunConfig {
	reg := agenttool.NewToolRegistry()
	for _, tool := range tools {
		_ = reg.Register(tool)
	}
	return RunConfig{
		LoopConfig: LoopConfig{Model: "benchmark", Stream: stream},
		Batch: agenttool.BatchConfig{
			ToolExecutorConfig: agenttool.ToolExecutorConfig{Registry: reg},
		},
	}
}

func benchmarkAgentContext(turns int) *agentcore.AgentContext {
	messages := make(agentcore.MessageList, 0, turns+2)
	for i := 0; i < turns; i++ {
		messages = append(messages, agentcore.UserMessage{
			RoleField: agentcore.RoleUser,
			Content:   agentcore.ContentList{agentcore.NewTextContent("benchmark prompt with context for the agent loop")},
		})
	}
	return &agentcore.AgentContext{
		SystemPrompt: "You are a coding agent. Keep the answer concise and use tools when needed.",
		Messages:     messages,
		Tools:        []agentcore.AgentTool{benchmarkEchoTool{}},
	}
}

func BenchmarkAgentLoopToolTurn(b *testing.B) {
	template := benchmarkAgentContext(20)
	cfg := benchmarkLoopConfig(benchmarkToolStream(1), benchmarkEchoTool{})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		agentCtx := benchmarkAgentContextFrom(template)
		stream := agentLoop(context.Background(), agentCtx, cfg)
		for range stream.Events() {
		}
		if _, err := stream.Result(context.Background()); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkAgentLoopTextTurn(b *testing.B) {
	template := benchmarkAgentContext(20)
	cfg := benchmarkLoopConfig(benchmarkToolStream(0), benchmarkEchoTool{})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		agentCtx := benchmarkAgentContextFrom(template)
		stream := agentLoop(context.Background(), agentCtx, cfg)
		for range stream.Events() {
		}
		if _, err := stream.Result(context.Background()); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkAgentLoopStreamingText(b *testing.B) {
	const chunks = 500
	streamFn := func(ctx context.Context, _ string, _ provider.LlmContext, _ provider.StreamConfig) (*provider.AssistantMessageEventStream, error) {
		s := provider.NewAssistantMessageEventStream(0)
		go func() {
			var text strings.Builder
			text.Grow(chunks * 14)
			_ = s.Emit(ctx, provider.StreamStartEvent{Partial: agentcore.AssistantMessage{RoleField: agentcore.RoleAssistant}})
			for i := 0; i < chunks; i++ {
				text.WriteString("token...value ")
				partial := agentcore.AssistantMessage{
					RoleField: agentcore.RoleAssistant,
					Content:   agentcore.ContentList{agentcore.NewTextContent(text.String())},
				}
				_ = s.Emit(ctx, provider.StreamTextEvent{Partial: partial})
			}
			final := agentcore.AssistantMessage{
				RoleField:  agentcore.RoleAssistant,
				StopReason: agentcore.StopReasonEndTurn,
				Content:    agentcore.ContentList{agentcore.NewTextContent(text.String())},
			}
			_ = s.Emit(ctx, provider.StreamDoneEvent{Message: final})
			s.Close()
		}()
		return s, nil
	}
	cfg := benchmarkLoopConfig(streamFn)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		agentCtx := benchmarkAgentContext(20)
		stream := agentLoop(context.Background(), agentCtx, cfg)
		for range stream.Events() {
		}
		if _, err := stream.Result(context.Background()); err != nil {
			b.Fatal(err)
		}
	}
}

func benchmarkAgentContextFrom(template *agentcore.AgentContext) *agentcore.AgentContext {
	messages := make(agentcore.MessageList, len(template.Messages))
	copy(messages, template.Messages)
	return &agentcore.AgentContext{
		SystemPrompt: template.SystemPrompt,
		Messages:     messages,
		Tools:        template.Tools,
	}
}
