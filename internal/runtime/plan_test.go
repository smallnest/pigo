package runtime

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/provider"
)

func TestPlanStateLifecycle(t *testing.T) {
	var nilState *PlanState
	if nilState.Active() {
		t.Fatal("nil PlanState should not be active")
	}
	nilState.Enter("ignored")
	nilState.Exit()
	nilState.RecordPlan("ignored")
	nilState.Clear()
	if snap := nilState.Snapshot(); snap.Active || snap.Task != "" || snap.LastPlan != "" {
		t.Fatalf("nil snapshot = %+v, want zero value", snap)
	}

	st := NewPlanState()
	st.Enter("add rate limiter")
	if !st.Active() {
		t.Fatal("expected plan mode active after Enter")
	}
	st.RecordPlan("## Plan\n1. Add bucket")
	snap := st.Snapshot()
	if snap.Task != "add rate limiter" || snap.LastPlan != "## Plan\n1. Add bucket" || snap.StartedAt.IsZero() {
		t.Fatalf("unexpected snapshot after RecordPlan: %+v", snap)
	}

	// Exit keeps task & draft so /plan proceed and /plan goal can reference them.
	st.Exit()
	if st.Active() {
		t.Fatal("expected plan mode inactive after Exit")
	}
	if got := st.Snapshot(); got.Task != "add rate limiter" || got.LastPlan == "" {
		t.Fatalf("Exit should retain task and draft, got %+v", got)
	}
	// Recording while inactive must be ignored.
	st.RecordPlan("should not overwrite")
	if got := st.Snapshot().LastPlan; got != "## Plan\n1. Add bucket" {
		t.Fatalf("RecordPlan while inactive overwrote draft: %q", got)
	}

	// Re-entering with a new task resets the previous draft.
	st.Enter("second task")
	if got := st.Snapshot(); !got.Active || got.Task != "second task" || got.LastPlan != "" {
		t.Fatalf("re-enter with new task failed: %+v", got)
	}

	st.Clear()
	if got := st.Snapshot(); got.Active || got.Task != "" || got.LastPlan != "" || !got.StartedAt.IsZero() {
		t.Fatalf("Clear did not reset state: %+v", got)
	}
}

func TestFilterPlanToolsAndBeforeToolCall(t *testing.T) {
	all := []agentcore.AgentTool{
		echoTool("read", agentcore.ToolExecutionParallel, false),
		echoTool("grep", agentcore.ToolExecutionParallel, false),
		echoTool("write", agentcore.ToolExecutionSequential, false),
		echoTool("edit", agentcore.ToolExecutionSequential, false),
		echoTool("bash", agentcore.ToolExecutionSequential, false),
		echoTool("task", agentcore.ToolExecutionSequential, false),
		echoTool("swarm", agentcore.ToolExecutionSequential, false),
	}

	filtered := FilterPlanTools(all)
	if len(filtered) != 2 || filtered[0].Name() != "read" || filtered[1].Name() != "grep" {
		t.Fatalf("FilterPlanTools kept %v, want [read grep]", toolNames(filtered))
	}
	if len(all) != 7 {
		t.Fatalf("FilterPlanTools mutated input slice")
	}

	onlyMutating := FilterPlanTools([]agentcore.AgentTool{echoTool("write", agentcore.ToolExecutionSequential, false)})
	if onlyMutating == nil || len(onlyMutating) != 0 {
		t.Fatalf("all-filtered slice should be non-nil empty, got %#v", onlyMutating)
	}

	st := NewPlanState()
	hook := PlanBeforeToolCall(st)
	if dec := hook(context.Background(), agentcore.AgentToolCall{Name: "write"}); dec != nil {
		t.Fatalf("inactive plan mode should not block write, got %+v", dec)
	}

	st.Enter("refactor")
	if dec := hook(context.Background(), agentcore.AgentToolCall{Name: "read"}); dec != nil {
		t.Fatalf("active plan mode must allow read, got %+v", dec)
	}
	dec := hook(context.Background(), agentcore.AgentToolCall{Name: "bash"})
	if dec == nil || !dec.Block {
		t.Fatalf("active plan mode must block bash, got %+v", dec)
	}
	if dec.Content == nil || !strings.Contains(agentcore.ContentToText(*dec.Content), "plan mode") {
		t.Fatalf("block message missing plan mode explanation: %+v", dec.Content)
	}

	st.Exit()
	if dec := hook(context.Background(), agentcore.AgentToolCall{Name: "bash"}); dec != nil {
		t.Fatalf("exited plan mode should allow bash, got %+v", dec)
	}
}

func TestPlanReminderProviderAndFormatters(t *testing.T) {
	st := NewPlanState()
	p := &PlanReminderProvider{State: st}
	if _, ok := p.Reminder(context.Background(), nil); ok {
		t.Fatal("inactive plan state should not emit reminder")
	}
	st.Enter("design cache")
	body, ok := p.Reminder(context.Background(), nil)
	if !ok {
		t.Fatal("active plan state should emit reminder")
	}
	for _, want := range []string{"PLAN MODE (read-only)", "design cache", "Implementation Plan"} {
		if !strings.Contains(body, want) {
			t.Errorf("reminder missing %q:\n%s", want, body)
		}
	}

	if got := FormatPlanPrompt("   "); got != "" {
		t.Errorf("blank FormatPlanPrompt = %q, want empty", got)
	}
	prompt := FormatPlanPrompt("split auth package")
	for _, want := range []string{"split auth package", "Scope", "Affected Files & Symbols", "Verification Plan"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("FormatPlanPrompt missing %q:\n%s", want, prompt)
		}
	}
	if got := FormatPlanProceedPrompt("skip docs"); !strings.Contains(got, "approved") || !strings.Contains(got, "skip docs") {
		t.Errorf("FormatPlanProceedPrompt unexpected: %q", got)
	}
	goalObj := FormatPlanGoalObjective(st.Snapshot(), "run -race")
	for _, want := range []string{"approved implementation plan", "design cache", "run -race", "goal_complete"} {
		if !strings.Contains(goalObj, want) {
			t.Errorf("FormatPlanGoalObjective missing %q:\n%s", want, goalObj)
		}
	}
	status := FormatPlanStatus(st.Snapshot())
	if !strings.Contains(status, "plan mode: on (read-only)") || !strings.Contains(status, "design cache") {
		t.Errorf("FormatPlanStatus unexpected:\n%s", status)
	}
}

func TestAgentLoopPlanModeHidesAndBlocksMutatingTools(t *testing.T) {
	st := NewPlanState()
	st.Enter("explore only")

	var seenTools [][]string
	writeRan := false
	readTool := echoTool("read", agentcore.ToolExecutionParallel, false)
	writeTool := execTool{
		name: "write",
		run: func(ctx context.Context, id string, args json.RawMessage, onUpdate agentcore.ToolUpdateFunc) (agentcore.AgentToolResult, error) {
			writeRan = true
			return agentcore.AgentToolResult{Content: agentcore.ContentList{agentcore.NewTextContent("wrote")}}, nil
		},
	}

	callIdx := 0
	streamFn := func(ctx context.Context, model string, llm provider.LlmContext, cfg provider.StreamConfig) (*provider.AssistantMessageEventStream, error) {
		seenTools = append(seenTools, toolNames(llm.Tools))
		var msg agentcore.AssistantMessage
		if callIdx == 0 {
			// Force a write call even though write is hidden to prove BeforeToolCall blocks it too.
			msg = oneToolAssistant("c1", "write")
		} else {
			msg = agentcore.AssistantMessage{RoleField: agentcore.RoleAssistant, StopReason: agentcore.StopReasonEndTurn, Content: agentcore.ContentList{agentcore.NewTextContent("plan done")}}
		}
		callIdx++
		s := provider.NewAssistantMessageEventStream(0)
		go func() {
			_ = s.Emit(ctx, provider.StreamDoneEvent{Message: msg})
			s.Close()
		}()
		return s, nil
	}

	cfg := newRunCfg(streamFn, readTool, writeTool)
	cfg.TransformTools = FilterPlanTools
	cfg.Batch.ToolExecutorConfig.BeforeToolCall = PlanBeforeToolCall(st)
	agentCtx := &agentcore.AgentContext{
		Messages: agentcore.MessageList{agentcore.UserMessage{RoleField: agentcore.RoleUser, Content: agentcore.ContentList{agentcore.NewTextContent("plan")}}},
		Tools:    []agentcore.AgentTool{readTool, writeTool},
	}

	collectStream(t, agentLoop(context.Background(), agentCtx, cfg))

	if len(seenTools) != 2 {
		t.Fatalf("expected 2 LLM calls, got %d", len(seenTools))
	}
	for i, names := range seenTools {
		if len(names) != 1 || names[0] != "read" {
			t.Errorf("turn %d advertised tools = %v, want [read]", i, names)
		}
	}
	if writeRan {
		t.Fatal("write tool executed despite active plan mode")
	}
	if len(agentCtx.Tools) != 2 {
		t.Fatalf("agentCtx.Tools mutated: len = %d, want 2", len(agentCtx.Tools))
	}

	// After exiting plan mode, a normal turn sees both tools again.
	st.Exit()
	cfg.TransformTools = nil
	collectStream(t, agentLoop(context.Background(), agentCtx, cfg))
	if last := seenTools[len(seenTools)-1]; len(last) != 2 {
		t.Fatalf("after exiting plan mode, advertised tools = %v, want [read write]", last)
	}
}

func toolNames(tools []agentcore.AgentTool) []string {
	out := make([]string, len(tools))
	for i, tl := range tools {
		out[i] = tl.Name()
	}
	return out
}
