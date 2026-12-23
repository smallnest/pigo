package repl

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/agenttool"
	"github.com/smallnest/pigo/internal/provider"
	"github.com/smallnest/pigo/internal/runtime"
)

type captureTool struct {
	name string
	ran  *bool
}

func (c captureTool) Name() string        { return c.name }
func (c captureTool) Description() string { return c.name }
func (c captureTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object"}`)
}
func (c captureTool) ExecutionMode() agentcore.ToolExecutionMode {
	return agentcore.ToolExecutionSequential
}
func (c captureTool) Execute(ctx context.Context, id string, args json.RawMessage, onUpdate agentcore.ToolUpdateFunc) (agentcore.AgentToolResult, error) {
	if c.ran != nil {
		*c.ran = true
	}
	return agentcore.AgentToolResult{Content: agentcore.ContentList{agentcore.NewTextContent(c.name + " ok")}}, nil
}

type scriptedREPLProvider struct {
	replies []agentcore.AssistantMessage
	reqs    []provider.CompletionRequest
	calls   int
}

func (p *scriptedREPLProvider) Name() string { return "scripted" }
func (p *scriptedREPLProvider) Models() []provider.Model {
	return []provider.Model{{Provider: "scripted", ID: "scripted"}}
}
func (p *scriptedREPLProvider) StreamCompletion(ctx context.Context, req provider.CompletionRequest) (*provider.AssistantMessageEventStream, error) {
	p.reqs = append(p.reqs, req)
	var final agentcore.AssistantMessage
	if p.calls < len(p.replies) {
		final = p.replies[p.calls]
	} else {
		final = agentcore.AssistantMessage{
			RoleField:  agentcore.RoleAssistant,
			StopReason: agentcore.StopReasonEndTurn,
			Content:    agentcore.ContentList{agentcore.NewTextContent("done")},
		}
	}
	p.calls++
	s := provider.NewAssistantMessageEventStream(0)
	go func() {
		_ = s.Emit(ctx, provider.StreamDoneEvent{Message: final})
		s.Close()
	}()
	return s, nil
}

func TestREPLPlanModeBlocksMutatingToolsAndProceeds(t *testing.T) {
	writeRan := false
	readTool := captureTool{name: "read"}
	writeTool := captureTool{name: "write", ran: &writeRan}
	p := &scriptedREPLProvider{
		replies: []agentcore.AssistantMessage{
			{
				RoleField:  agentcore.RoleAssistant,
				StopReason: agentcore.StopReasonToolUse,
				Content:    agentcore.ContentList{agentcore.NewToolCallContent("c1", "write", json.RawMessage(`{}`))},
			},
			{
				RoleField:  agentcore.RoleAssistant,
				StopReason: agentcore.StopReasonEndTurn,
				Content:    agentcore.ContentList{agentcore.NewTextContent("## Plan\n1. Update auth")},
			},
			{
				RoleField:  agentcore.RoleAssistant,
				StopReason: agentcore.StopReasonEndTurn,
				Content:    agentcore.ContentList{agentcore.NewTextContent("implemented")},
			},
		},
	}

	deps, _ := newTestDeps(t, p)
	deps.agentCtx.Tools = []agentcore.AgentTool{readTool, writeTool}
	_ = deps.reg.Register(readTool)
	_ = deps.reg.Register(writeTool)
	deps.plan = runtime.NewPlanState()
	deps.goal = agenttool.NewGoalState()

	var out bytes.Buffer
	if err := runREPL(strings.NewReader("/plan refactor auth\n/plan status\n/plan proceed\n/exit\n"), &out, deps); err != nil {
		t.Fatalf("runREPL: %v", err)
	}
	if writeRan {
		t.Fatal("write tool executed during plan mode")
	}
	if len(p.reqs) < 3 {
		t.Fatalf("expected >= 3 provider requests, got %d", len(p.reqs))
	}
	// First two requests (plan turn) hide write; third request (proceed) restores both.
	if len(p.reqs[0].Context.Tools) != 1 || p.reqs[0].Context.Tools[0].Name() != "read" {
		t.Errorf("plan turn tools = %d, want only [read]", len(p.reqs[0].Context.Tools))
	}
	if len(p.reqs[2].Context.Tools) != 2 {
		t.Errorf("proceed turn tools = %d, want [read write]", len(p.reqs[2].Context.Tools))
	}
	if deps.plan.Active() {
		t.Fatal("plan mode should be off after /plan proceed")
	}
	if !strings.Contains(out.String(), "plan mode: on (read-only)") {
		t.Errorf("missing /plan status output:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "captured (ready for /plan proceed") {
		t.Errorf("expected captured draft in /plan status:\n%s", out.String())
	}
}

func TestREPLGoalAdvertisesToolsAndCompletes(t *testing.T) {
	p := &scriptedREPLProvider{
		replies: []agentcore.AssistantMessage{
			{
				RoleField:  agentcore.RoleAssistant,
				StopReason: agentcore.StopReasonEndTurn,
				Content:    agentcore.ContentList{agentcore.NewTextContent("checking progress")},
			},
			{
				RoleField:  agentcore.RoleAssistant,
				StopReason: agentcore.StopReasonToolUse,
				Content: agentcore.ContentList{agentcore.NewToolCallContent(
					"g1", "goal_complete", json.RawMessage(`{"summary":"all checks passed"}`),
				)},
			},
		},
	}

	deps, _ := newTestDeps(t, p)
	deps.agentCtx.Tools = []agentcore.AgentTool{captureTool{name: "read"}}
	deps.goal = agenttool.NewGoalState()
	deps.plan = runtime.NewPlanState()

	var out bytes.Buffer
	if err := runREPL(strings.NewReader("/goal verify repo\n/goal\n/goal cancel\n/exit\n"), &out, deps); err != nil {
		t.Fatalf("runREPL: %v", err)
	}
	if len(p.reqs) != 2 {
		t.Fatalf("expected 2 provider calls (initial + continuation), got %d", len(p.reqs))
	}
	hasComplete := false
	for _, tl := range p.reqs[0].Context.Tools {
		if tl.Name() == "goal_complete" {
			hasComplete = true
		}
	}
	if !hasComplete {
		t.Fatalf("goal_complete tool schema was not advertised to provider in /goal")
	}
	if snap := deps.goal.Snapshot(); snap.Status != agenttool.GoalComplete {
		t.Fatalf("goal status = %q, want complete", snap.Status)
	}
	if !strings.Contains(out.String(), "goal complete: all checks passed") {
		t.Errorf("missing goal complete banner:\n%s", out.String())
	}
}
