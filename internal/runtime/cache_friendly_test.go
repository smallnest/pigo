package runtime

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/provider"
)

// TestLoopPassesSessionIDAsPromptCacheKey verifies the loop forwards its
// SessionID in StreamConfig.Extra["prompt_cache_key"] and does not mutate the
// caller's shared Extra map.
func TestLoopPassesSessionIDAsPromptCacheKey(t *testing.T) {
	var got map[string]any
	shared := map[string]any{"max_tokens": 4096}
	cfg := newRunCfg(nil)
	cfg.SessionID = "sess-42"
	cfg.Extra = shared
	inner := scriptedStream([]agentcore.AssistantMessage{
		{RoleField: agentcore.RoleAssistant, StopReason: agentcore.StopReasonEndTurn, Content: agentcore.ContentList{agentcore.NewTextContent("ok")}},
	})
	cfg.LoopConfig.Stream = func(ctx context.Context, model string, llm provider.LlmContext, sc provider.StreamConfig) (*provider.AssistantMessageEventStream, error) {
		got = sc.Extra
		return inner(ctx, model, llm, sc)
	}
	agentCtx := &agentcore.AgentContext{Messages: agentcore.MessageList{agentcore.UserMessage{RoleField: agentcore.RoleUser}}}
	collectStream(t, agentLoop(context.Background(), agentCtx, cfg))

	if got["prompt_cache_key"] != "sess-42" {
		t.Errorf("prompt_cache_key = %v, want sess-42", got["prompt_cache_key"])
	}
	if got["max_tokens"] != 4096 {
		t.Errorf("max_tokens = %v, want 4096 (Extra must be preserved)", got["max_tokens"])
	}
	if _, leaked := shared["prompt_cache_key"]; leaked {
		t.Errorf("caller's Extra map was mutated: %v", shared)
	}
}

// TestTelemetrySumsCacheTokens verifies CacheRead/Write and Input tokens from
// TurnEnd usage are summed into the summary event.
func TestTelemetrySumsCacheTokens(t *testing.T) {
	tel := newTelemetry()
	u1 := &agentcore.Usage{InputTokens: 100, OutputTokens: 5, CacheReadTokens: 80, CacheWriteTokens: 10}
	u2 := &agentcore.Usage{InputTokens: 50, OutputTokens: 3, CacheReadTokens: 40}
	tel.observe(agentcore.MessageEndEvent{Message: agentcore.AssistantMessage{ResponseID: "r1", Usage: u1}})
	tel.observe(agentcore.MessageEndEvent{Message: agentcore.AssistantMessage{ResponseID: "r2", Usage: u2}})
	// TurnEnd re-delivers the same final message; it must not double count.
	tel.observe(agentcore.TurnEndEvent{Message: agentcore.AssistantMessage{ResponseID: "r2", Usage: u2}})
	sum := tel.summary()
	if sum.InputTokens != 150 || sum.CacheReadTokens != 120 || sum.CacheWriteTokens != 10 {
		t.Errorf("cache totals = input %d read %d write %d, want 150/120/10",
			sum.InputTokens, sum.CacheReadTokens, sum.CacheWriteTokens)
	}
}

// TestDateReminderIsEphemeralAndSystemPromptStable verifies (1) the date
// arrives as a <system-reminder> in the request, never in persisted history,
// and (2) two BuildSystemPrompt calls on different days return identical
// bytes, so the cached system prefix never changes.
func TestDateReminderIsEphemeralAndSystemPromptStable(t *testing.T) {
	day1, _ := BuildSystemPrompt(PromptConfig{WorkingDir: "/work", ReadFile: func(string) ([]byte, error) { return nil, os.ErrNotExist }, Now: fixedTime})
	day2, _ := BuildSystemPrompt(PromptConfig{WorkingDir: "/work", ReadFile: func(string) ([]byte, error) { return nil, os.ErrNotExist }, Now: func() time.Time { return fixedTime().Add(48 * time.Hour) }})
	if day1 != day2 {
		t.Errorf("system prompt changed across days:\n--- day1 ---\n%s\n--- day2 ---\n%s", day1, day2)
	}
	if strings.Contains(day1, "Date:") {
		t.Errorf("system prompt still embeds a date:\n%s", day1)
	}

	reg := NewReminderRegistry(&DateReminderProvider{Now: fixedTime})
	agentCtx := &agentcore.AgentContext{Messages: agentcore.MessageList{agentcore.UserMessage{RoleField: agentcore.RoleUser}}}
	seen := reminderTextsInRequest(t, reg, agentCtx)
	found := false
	for _, s := range seen {
		if strings.Contains(s, "2026-07-10") && strings.Contains(s, "<system-reminder>") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a date system-reminder, saw %v", seen)
	}
	for _, m := range agentCtx.Messages {
		if um, ok := m.(agentcore.UserMessage); ok && strings.Contains(agentcore.ContentToText(um.Content), "2026-07-10") {
			t.Errorf("date leaked into persisted history: %+v", um)
		}
	}
}

// TestLoopTelemetryCountsCacheUsagePerResponse verifies the run-level
// telemetry totals pick up per-response cache tokens from every assistant
// message (including tool-calling turns) and do not double count the final
// message that TurnEnd re-delivers.
func TestLoopTelemetryCountsCacheUsagePerResponse(t *testing.T) {
	u1 := &agentcore.Usage{InputTokens: 100, OutputTokens: 5, CacheReadTokens: 80, CacheWriteTokens: 10}
	u2 := &agentcore.Usage{InputTokens: 50, OutputTokens: 3, CacheReadTokens: 40}
	toolTurn := oneToolAssistant("c1", "echo")
	toolTurn.Usage = u1
	toolTurn.ResponseID = "resp-1"
	finalTurn := agentcore.AssistantMessage{
		RoleField: agentcore.RoleAssistant, StopReason: agentcore.StopReasonEndTurn,
		ResponseID: "resp-2", Usage: u2,
		Content: agentcore.ContentList{agentcore.NewTextContent("done")},
	}
	cfg := newRunCfg(scriptedStream([]agentcore.AssistantMessage{toolTurn, finalTurn}), echoTool("echo", agentcore.ToolExecutionParallel, false))
	agentCtx := &agentcore.AgentContext{Messages: agentcore.MessageList{agentcore.UserMessage{RoleField: agentcore.RoleUser}}}

	events := collectEvents(t, agentLoop(context.Background(), agentCtx, cfg))
	te := findTelemetry(events)
	if te == nil {
		t.Fatal("expected a TelemetryEvent")
	}
	if te.InputTokens != 150 || te.CacheReadTokens != 120 || te.CacheWriteTokens != 10 {
		t.Errorf("telemetry cache totals = input %d read %d write %d, want 150/120/10",
			te.InputTokens, te.CacheReadTokens, te.CacheWriteTokens)
	}
}
