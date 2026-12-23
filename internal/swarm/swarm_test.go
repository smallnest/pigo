package swarm

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/cli/config"
	"github.com/smallnest/pigo/internal/provider"
)

func fakeTextStream(reply string) provider.StreamFn {
	return func(_ context.Context, model string, _ provider.LlmContext, _ provider.StreamConfig) (*provider.AssistantMessageEventStream, error) {
		s := provider.NewAssistantMessageEventStream(4)
		go func() {
			defer s.Close()
			partial := agentcore.AssistantMessage{RoleField: agentcore.RoleAssistant, Model: model}
			withText := partial
			withText.Content = agentcore.ContentList{agentcore.NewTextContent(reply)}
			final := withText
			final.StopReason = agentcore.StopReasonEndTurn
			s.TryEmit(provider.StreamStartEvent{Partial: partial})
			s.TryEmit(provider.StreamTextEvent{Partial: withText})
			s.TryEmit(provider.StreamDoneEvent{Message: final})
		}()
		return s, nil
	}
}

func newTestManager(t *testing.T, streamFn func(ResolvedLLM) provider.StreamFn, sem chan struct{}) *Manager {
	t.Helper()
	resolver := NewLLMResolver(func() ParentLLM {
		return ParentLLM{Model: "parent-model", ProviderName: "anthropic"}
	}, config.FileConfig{}, func(string) string { return "" })
	resolver.SetStreamOverrideForTest(streamFn)
	return NewManager(ManagerConfig{
		RepoRoot: t.TempDir(),
		Resolver: resolver,
		Sem:      sem,
		ChildTools: func(string) []agentcore.AgentTool {
			return nil
		},
	})
}

func TestSwarmMultiModelFanOutAndProgress(t *testing.T) {
	var seenMu sync.Mutex
	seenModels := map[string]bool{}
	mgr := newTestManager(t, func(r ResolvedLLM) provider.StreamFn {
		return func(ctx context.Context, model string, llm provider.LlmContext, cfg provider.StreamConfig) (*provider.AssistantMessageEventStream, error) {
			seenMu.Lock()
			seenModels[model] = true
			seenMu.Unlock()
			// Verify nesting guard: workers must never see task or swarm tools.
			for _, tl := range llm.Tools {
				if tl.Name() == "task" || tl.Name() == "swarm" {
					t.Errorf("worker received forbidden nesting tool %q", tl.Name())
				}
			}
			return fakeTextStream("reply from "+model)(ctx, model, llm, cfg)
		}
	}, make(chan struct{}, 2))
	defer mgr.Close()

	var evMu sync.Mutex
	var progress []agentcore.SubAgentProgressEvent
	ctx := agentcore.WithProgressEmitter(context.Background(), func(_ context.Context, ev agentcore.AgentEvent) error {
		if pe, ok := ev.(agentcore.SubAgentProgressEvent); ok {
			evMu.Lock()
			progress = append(progress, pe)
			evMu.Unlock()
		}
		return nil
	})

	results, err := mgr.Add(ctx, "call-1", AddRequest{
		Name:   "panel",
		Brief:  "review the design",
		Models: []string{"model-a", "model-b"},
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("got %d results, want 2", len(results))
	}
	if !seenModels["model-a"] || !seenModels["model-b"] {
		t.Fatalf("expected both models called, got %v", seenModels)
	}
	for _, r := range results {
		if r.State != WorkerWaiting {
			t.Errorf("worker %s state = %q, want waiting", r.Name, r.State)
		}
		if !strings.Contains(r.Output, "reply from "+r.Model) {
			t.Errorf("worker %s output = %q", r.Name, r.Output)
		}
	}

	// Verify progress events carry Model and end with Done=true per worker.
	doneCount := 0
	modelSeen := false
	for _, pe := range progress {
		if pe.Model != "" {
			modelSeen = true
		}
		if pe.Done {
			doneCount++
		}
	}
	if !modelSeen {
		t.Error("expected SubAgentProgressEvent.Model to be populated")
	}
	if doneCount != 2 {
		t.Errorf("expected 2 Done progress events, got %d", doneCount)
	}
}

func TestSwarmSendAndSwitchModelPreservesHistory(t *testing.T) {
	var turnCount atomic.Int32
	mgr := newTestManager(t, func(r ResolvedLLM) provider.StreamFn {
		return func(ctx context.Context, model string, llm provider.LlmContext, cfg provider.StreamConfig) (*provider.AssistantMessageEventStream, error) {
			n := turnCount.Add(1)
			reply := fmt.Sprintf("turn=%d model=%s msgs=%d", n, model, len(llm.Messages))
			return fakeTextStream(reply)(ctx, model, llm, cfg)
		}
	}, nil)
	defer mgr.Close()

	res, err := mgr.Add(context.Background(), "c1", AddRequest{
		Name:  "coder",
		Brief: "first task",
		Model: "alpha-llm",
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if !strings.Contains(res[0].Output, "model=alpha-llm") {
		t.Fatalf("turn 1 unexpected output: %q", res[0].Output)
	}

	switched, err := mgr.SwitchModel("coder", ModelRequest{Model: "beta-llm"})
	if err != nil {
		t.Fatalf("SwitchModel: %v", err)
	}
	if len(switched) != 1 || switched[0].NewModel != "beta-llm" {
		t.Fatalf("unexpected SwitchModel result: %+v", switched)
	}

	follow, err := mgr.Send(context.Background(), "c2", "coder", "continue please", true)
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if !strings.Contains(follow.Output, "model=beta-llm") || !strings.Contains(follow.Output, "msgs=3") {
		t.Fatalf("expected beta-llm with 3 messages (preserved history), got %q", follow.Output)
	}
}

func TestSwarmBackgroundWaitKillAndBoard(t *testing.T) {
	gate := make(chan struct{})
	mgr := newTestManager(t, func(r ResolvedLLM) provider.StreamFn {
		return func(ctx context.Context, model string, llm provider.LlmContext, cfg provider.StreamConfig) (*provider.AssistantMessageEventStream, error) {
			select {
			case <-gate:
				return fakeTextStream("finished")(ctx, model, llm, cfg)
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}, nil)
	defer mgr.Close()

	waitFalse := false
	spawned, err := mgr.Add(context.Background(), "c1", AddRequest{
		Name:  "bg",
		Brief: "long job",
		Model: "fast-llm",
		Wait:  &waitFalse,
	})
	if err != nil {
		t.Fatalf("Add(wait=false): %v", err)
	}
	if len(spawned) != 1 || spawned[0].State != WorkerWorking {
		t.Fatalf("expected 1 working worker, got %+v", spawned)
	}

	// Board tool post & read roundtrip.
	bt := &BoardTool{mgr: mgr, self: "peer"}
	if _, err := bt.Execute(context.Background(), "b1", json.RawMessage(`{"action":"post","to":"bg","content":"heads up"}`), nil); err != nil {
		t.Fatalf("board post: %v", err)
	}
	readRes, err := bt.Execute(context.Background(), "b2", json.RawMessage(`{"action":"read","limit":10}`), nil)
	if err != nil {
		t.Fatalf("board read: %v", err)
	}
	if !strings.Contains(agentcore.ContentToText(readRes.Content), "heads up") {
		t.Fatalf("board read missing posted note: %s", agentcore.ContentToText(readRes.Content))
	}

	// Release background worker and wait.
	close(gate)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done, err := mgr.Wait(ctx, "bg")
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if len(done) != 1 || done[0].State != WorkerWaiting || done[0].Output != "finished" {
		t.Fatalf("unexpected Wait result: %+v", done)
	}

	notes, err := mgr.Kill("bg")
	if err != nil || len(notes) != 1 {
		t.Fatalf("Kill = (%v, %v)", notes, err)
	}
}

func TestSwarmToolRejectsConflictingFanOut(t *testing.T) {
	mgr := newTestManager(t, func(r ResolvedLLM) provider.StreamFn {
		return fakeTextStream("ok")
	}, nil)
	defer mgr.Close()

	_, err := mgr.Tool().Execute(context.Background(), "t1", json.RawMessage(`{
		"action": "add",
		"name": "x",
		"brief": "go",
		"n": 2,
		"models": ["a", "b"]
	}`), nil)
	if err == nil || !strings.Contains(err.Error(), "at most one fan-out mode") {
		t.Fatalf("expected fan-out conflict error, got %v", err)
	}
}

func TestSwarmDetachedWorkerSurvivesClosedParentStream(t *testing.T) {
	gate := make(chan struct{})
	mgr := newTestManager(t, func(r ResolvedLLM) provider.StreamFn {
		return func(ctx context.Context, model string, llm provider.LlmContext, cfg provider.StreamConfig) (*provider.AssistantMessageEventStream, error) {
			<-gate
			return fakeTextStream("survived")(ctx, model, llm, cfg)
		}
	}, nil)
	defer mgr.Close()

	// Simulate a parent run's EventStream channel that closes when the turn ends.
	parentStream := agentcore.NewEventStream[agentcore.AgentEvent, []agentcore.AgentMessage](4)
	ctx := agentcore.WithProgressEmitter(context.Background(), parentStream.Emit)

	waitFalse := false
	if _, err := mgr.Add(ctx, "parent-call", AddRequest{
		Name:  "bg",
		Brief: "detached task",
		Model: "model-a",
		Wait:  &waitFalse,
	}); err != nil {
		t.Fatalf("Add(wait=false): %v", err)
	}
	// Close the parent stream BEFORE releasing the detached worker. If the
	// worker retained parentStream.Emit it would panic with send on closed channel.
	parentStream.Close()
	close(gate)

	done, err := mgr.Wait(context.Background(), "bg")
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if len(done) != 1 || done[0].State != WorkerWaiting || done[0].Output != "survived" {
		t.Fatalf("unexpected detached result: %+v", done)
	}
}

func TestSwarmParallelAddDuplicateName(t *testing.T) {
	gate := make(chan struct{})
	mgr := newTestManager(t, func(r ResolvedLLM) provider.StreamFn {
		return func(ctx context.Context, model string, llm provider.LlmContext, cfg provider.StreamConfig) (*provider.AssistantMessageEventStream, error) {
			<-gate
			return fakeTextStream("ok")(ctx, model, llm, cfg)
		}
	}, nil)
	defer mgr.Close()

	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := mgr.Add(context.Background(), "c", AddRequest{Name: "dup", Brief: "go", Model: "m"})
			errs <- err
		}()
	}
	time.Sleep(25 * time.Millisecond)
	close(gate)
	wg.Wait()
	close(errs)

	okCount, errCount := 0, 0
	for err := range errs {
		if err == nil {
			okCount++
		} else {
			errCount++
		}
	}
	if okCount != 1 || errCount != 1 {
		t.Fatalf("expected exactly 1 success and 1 duplicate error, got ok=%d err=%d", okCount, errCount)
	}
}

func TestSwarmAddRejectsEmptyTaskSlice(t *testing.T) {
	mgr := newTestManager(t, func(r ResolvedLLM) provider.StreamFn {
		return fakeTextStream("ok")
	}, nil)
	defer mgr.Close()

	if _, err := mgr.Add(context.Background(), "c", AddRequest{Name: "s", Brief: "", Tasks: []string{""}}); err == nil {
		t.Fatal("expected error for empty brief/task slice")
	}
}

func TestSwarmKillDirtyWorktreePreservesEditsAndAllowsNameReuse(t *testing.T) {
	repo := initTestRepo(t)
	resolver := NewLLMResolver(func() ParentLLM {
		return ParentLLM{Model: "parent", ProviderName: "anthropic"}
	}, config.FileConfig{}, func(string) string { return "" })
	resolver.SetStreamOverrideForTest(func(ResolvedLLM) provider.StreamFn {
		return fakeTextStream("done")
	})
	mgr := NewManager(ManagerConfig{RepoRoot: repo, Resolver: resolver})
	defer mgr.Close()

	res, err := mgr.Add(context.Background(), "c1", AddRequest{
		Name:      "wt",
		Brief:     "edit file",
		Workspace: "worktree",
	})
	if err != nil {
		t.Fatalf("Add worktree: %v", err)
	}
	dirtyFile := filepath.Join(res[0].WorkDir, "uncommitted.txt")
	if err := os.WriteFile(dirtyFile, []byte("precious"), 0o644); err != nil {
		t.Fatal(err)
	}

	notes, err := mgr.Kill("wt")
	if err != nil {
		t.Fatalf("Kill: %v", err)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "kept dirty worktree") {
		t.Fatalf("expected dirty worktree kept note, got %v", notes)
	}
	if _, err := os.Stat(dirtyFile); err != nil {
		t.Fatalf("expected uncommitted file preserved, got %v", err)
	}
	t.Cleanup(func() {
		_ = RemoveWorktree(context.Background(), repo, res[0].WorkDir, res[0].Branch, true)
	})

	// Re-adding the same worker name succeeds with a distinct branch.
	res2, err := mgr.Add(context.Background(), "c2", AddRequest{
		Name:      "wt",
		Brief:     "second try",
		Workspace: "worktree",
	})
	if err != nil {
		t.Fatalf("re-Add worktree with same name failed: %v", err)
	}
	t.Cleanup(func() {
		_ = RemoveWorktree(context.Background(), repo, res2[0].WorkDir, res2[0].Branch, true)
	})
	if res2[0].Branch == res[0].Branch {
		t.Fatalf("expected distinct branch on reuse, both got %q", res2[0].Branch)
	}
}
