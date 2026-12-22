package runtime

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/agenttool"
	"github.com/smallnest/pigo/internal/provider"
	"github.com/smallnest/pigo/internal/subagentstatus"
)

func TestTaskRecordsLiveAndFinishedStatus(t *testing.T) {
	tracker := subagentstatus.NewWithOptions(subagentstatus.Options{
		Path: t.TempDir() + "/status.json",
		Now:  time.Now,
	})
	started := make(chan struct{})
	release := make(chan struct{})
	readTool := execTool{
		name: "read",
		run: func(ctx context.Context, id string, args json.RawMessage, onUpdate agentcore.ToolUpdateFunc) (agentcore.AgentToolResult, error) {
			close(started)
			<-release
			return agentcore.AgentToolResult{Content: agentcore.ContentList{agentcore.NewTextContent("body")}}, nil
		},
	}
	child := &fauxProvider{
		name:   "faux-child",
		models: []provider.Model{{Provider: "faux-child", ID: "child"}},
		turns:  []fauxTurn{toolCallTurn("t1", "read", `{}`), textTurn("done")},
	}
	reg := agenttool.NewToolRegistry()
	_ = reg.Register(readTool)
	tool := NewTaskTool(func() RunConfig {
		return RunConfig{
			LoopConfig: LoopConfig{Model: "child", Stream: provider.StreamFnFromProvider(child)},
			Batch:      agenttool.BatchConfig{ToolExecutorConfig: agenttool.ToolExecutorConfig{Registry: reg}},
		}
	}, nil)

	ctx := subagentstatus.WithTracker(context.Background(), tracker)
	done := make(chan error, 1)
	go func() {
		_, err := tool.Execute(ctx, "call-1", json.RawMessage(`{"description":"read repo","prompt":"go"}`), nil)
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("child tool did not start")
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		snap := tracker.Snapshot()
		if len(snap.Subagents) == 1 && snap.Subagents[0].State == subagentstatus.StateRunning && snap.Subagents[0].Tool == "Reading" {
			if snap.Subagents[0].Task != "read repo" || snap.Subagents[0].Type != "task" {
				t.Fatalf("running entry = %+v", snap.Subagents[0])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("running entry did not show Reading: %+v", snap)
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("Execute: %v", err)
	}
	snap := tracker.Snapshot()
	if len(snap.Subagents) != 1 || snap.Subagents[0].State != subagentstatus.StateDone || snap.Subagents[0].End == 0 || snap.Subagents[0].Tool != "" {
		t.Fatalf("finished snapshot = %+v", snap)
	}
}

func TestTaskRecordsFailedStatus(t *testing.T) {
	tracker := subagentstatus.NewWithOptions(subagentstatus.Options{Path: t.TempDir() + "/status.json"})
	tool := NewTaskTool(func() RunConfig {
		return RunConfig{LoopConfig: LoopConfig{
			Model: "m",
			Stream: provider.StreamFn(func(ctx context.Context, model string, llm provider.LlmContext, cfg provider.StreamConfig) (*provider.AssistantMessageEventStream, error) {
				s := provider.NewAssistantMessageEventStream(1)
				go func() {
					defer s.Close()
					s.TryEmit(provider.StreamErrorEvent{Message: agentcore.AssistantMessage{
						RoleField:    agentcore.RoleAssistant,
						StopReason:   agentcore.StopReasonError,
						ErrorMessage: "boom",
					}})
				}()
				return s, nil
			}),
		}}
	}, nil)
	ctx := subagentstatus.WithTracker(context.Background(), tracker)
	if _, err := tool.Execute(ctx, "bad", json.RawMessage(`{"prompt":"fail"}`), nil); err == nil {
		t.Fatal("expected failed task")
	}
	snap := tracker.Snapshot()
	if len(snap.Subagents) != 1 || snap.Subagents[0].State != subagentstatus.StateFailed {
		t.Fatalf("failed snapshot = %+v", snap)
	}
}

func TestLoopAttachesSubagentTrackerFromConfig(t *testing.T) {
	tracker := subagentstatus.NewWithOptions(subagentstatus.Options{Path: t.TempDir() + "/status.json"})
	child := &fauxProvider{
		name:   "faux-child",
		models: []provider.Model{{Provider: "faux-child", ID: "child"}},
		turns:  []fauxTurn{textTurn("child done")},
	}
	taskTool := NewTaskTool(func() RunConfig {
		return RunConfig{
			LoopConfig: LoopConfig{Model: "child", Stream: provider.StreamFnFromProvider(child)},
			Batch:      agenttool.BatchConfig{ToolExecutorConfig: agenttool.ToolExecutorConfig{Registry: agenttool.NewToolRegistry()}},
		}
	}, nil)
	parent := &fauxProvider{
		name:   "faux-parent",
		models: []provider.Model{{Provider: "faux-parent", ID: "parent"}},
		turns:  []fauxTurn{toolCallTurn("call-x", "task", `{"description":"do work","prompt":"go"}`), textTurn("parent done")},
	}
	cfg := newFauxRunCfg(parent, taskTool)
	cfg.Subagents = tracker
	agentCtx := &agentcore.AgentContext{Messages: agentcore.MessageList{
		agentcore.UserMessage{RoleField: agentcore.RoleUser, Content: agentcore.ContentList{agentcore.NewTextContent("start")}},
	}}
	collectStream(t, agentLoop(context.Background(), agentCtx, cfg))

	snap := tracker.Snapshot()
	if len(snap.Subagents) != 1 {
		t.Fatalf("snapshot subagents = %d, want 1", len(snap.Subagents))
	}
	s := snap.Subagents[0]
	if s.ID != "call-x" || s.Task != "do work" || s.State != subagentstatus.StateDone {
		t.Fatalf("recorded subagent = %+v", s)
	}
}
