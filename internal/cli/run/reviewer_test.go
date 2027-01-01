package run

import (
	"context"
	"errors"
	"testing"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/provider"
	"github.com/smallnest/pigo/internal/swarm"
)

func TestIndependentReviewerCompletion(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if IndependentReviewer(" ") != nil {
		t.Fatal("unexpected default reviewer")
	}
	if _, err := IndependentReviewer("not-configured")(t.Context(), "{}", 32); err == nil {
		t.Fatal("unconfigured connection")
	}
	llm := swarm.ResolvedLLM{Model: "judge", MaxOutputTokens: 120, GetAPIKey: func(context.Context, string) string { return "fake-key" }}
	llm.Stream = func(ctx context.Context, model string, llm provider.LlmContext, cfg provider.StreamConfig) (*provider.AssistantMessageEventStream, error) {
		if model != "judge" || llm.SystemPrompt != reviewSystem || len(llm.Tools) != 0 || len(llm.Messages) != 1 || agentcore.ContentToText(llm.Messages[0].(agentcore.UserMessage).Content) != "{}" {
			t.Fatalf("leaked context: %+v", llm)
		}
		if cfg.APIKey != "fake-key" || cfg.Extra["max_tokens"] != 120 || cfg.ThinkingLevel != agentcore.ThinkingOff {
			t.Fatal("review stream config")
		}
		stream := provider.NewAssistantMessageEventStream(1)
		stream.TryEmit(provider.StreamDoneEvent{Message: agentcore.AssistantMessage{Content: agentcore.ContentList{agentcore.NewTextContent("result")}, Usage: &agentcore.Usage{OutputTokens: 7}, StopReason: agentcore.StopReasonEndTurn}})
		stream.Close()
		return stream, nil
	}
	answer, err := reviewCompletion(t.Context(), llm, "{}", 512)
	if err != nil || answer.Text != "result" || answer.Model != "judge" || answer.OutputTokens != 7 {
		t.Fatal(answer, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	llm.Stream = func(context.Context, string, provider.LlmContext, provider.StreamConfig) (*provider.AssistantMessageEventStream, error) {
		cancel()
		return provider.NewAssistantMessageEventStream(0), nil
	}
	if _, err := reviewCompletion(ctx, llm, "{}", 20); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
