package run

// Coverage for the cli-layer model-backed hook evaluator: "prompt" hooks run a
// single isolated completion, "agent" hooks run a sub-agent loop, both parse the
// model's JSON decision, and both surface model/parse failures as errors (which
// the Dispatcher then treats fail-open).

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/hooks"
	"github.com/smallnest/pigo/internal/provider"
)

// hookFakeProvider is a minimal provider.Provider whose single reply is scripted
// per test. It records the request so tests can assert on prompt wiring.
type hookFakeProvider struct {
	reply    string
	stop     string
	errText  string
	buildErr error
	calls    int
	lastReq  provider.CompletionRequest
}

func (p *hookFakeProvider) Name() string { return "fake" }
func (p *hookFakeProvider) Models() []provider.Model {
	return []provider.Model{{Provider: "fake", ID: "fake-model"}}
}

func (p *hookFakeProvider) StreamCompletion(ctx context.Context, req provider.CompletionRequest) (*provider.AssistantMessageEventStream, error) {
	p.calls++
	p.lastReq = req
	if p.buildErr != nil {
		return nil, p.buildErr
	}
	stop := p.stop
	if stop == "" {
		stop = agentcore.StopReasonEndTurn
	}
	final := agentcore.AssistantMessage{
		RoleField:    agentcore.RoleAssistant,
		Content:      agentcore.ContentList{agentcore.NewTextContent(p.reply)},
		StopReason:   stop,
		ErrorMessage: p.errText,
	}
	stream := provider.NewAssistantMessageEventStream(0)
	go func() {
		_ = stream.Emit(ctx, provider.StreamStartEvent{Partial: final})
		_ = stream.Emit(ctx, provider.StreamDoneEvent{Message: final})
		stream.Close()
	}()
	return stream, nil
}

func hookSettings(p provider.Provider) func() HookModelSettings {
	return func() HookModelSettings {
		return HookModelSettings{Model: "fake-model", ProviderName: "fake", Provider: p}
	}
}

func TestModelHookEvaluatorPromptApproves(t *testing.T) {
	p := &hookFakeProvider{reply: `{"decision":"approve","additionalContext":"all good"}`}
	ev := NewModelHookEvaluator(hookSettings(p))

	h := hooks.HookConfig{Type: "prompt", Prompt: "should we allow this?"}
	in := hooks.HookInput{EventType: "UserPromptSubmit", Prompt: "hello"}

	out, err := ev.Evaluate(context.Background(), h, in)
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if out.Decision != "approve" || out.AdditionalContext != "all good" {
		t.Fatalf("output = %+v, want approve + additionalContext", out)
	}
	if p.calls != 1 {
		t.Fatalf("provider calls = %d, want 1", p.calls)
	}
	// The hook instruction and the event payload must both reach the model, and
	// the request must carry no tools/history.
	if len(p.lastReq.Context.Tools) != 0 {
		t.Fatalf("prompt hook sent tools: %+v", p.lastReq.Context.Tools)
	}
	if len(p.lastReq.Context.Messages) != 1 {
		t.Fatalf("prompt hook sent %d messages, want 1", len(p.lastReq.Context.Messages))
	}
	um, ok := p.lastReq.Context.Messages[0].(agentcore.UserMessage)
	if !ok {
		t.Fatalf("message 0 is %T, want agentcore.UserMessage", p.lastReq.Context.Messages[0])
	}
	body := agentcore.ContentToText(um.Content)
	if !strings.Contains(body, "should we allow this?") || !strings.Contains(body, "hello") {
		t.Fatalf("user message missing instruction or payload: %q", body)
	}
}

func TestModelHookEvaluatorPromptBlocks(t *testing.T) {
	p := &hookFakeProvider{reply: "```json\n{\"decision\":\"block\",\"reason\":\"leaks a secret\"}\n```"}
	ev := NewModelHookEvaluator(hookSettings(p))

	out, err := ev.Evaluate(context.Background(), hooks.HookConfig{Type: "prompt", Prompt: "check"}, hooks.HookInput{EventType: "PreToolUse", ToolName: "bash"})
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if out.Decision != "block" || out.Reason != "leaks a secret" {
		t.Fatalf("output = %+v, want block", out)
	}
}

func TestModelHookEvaluatorUnparseableReplyErrors(t *testing.T) {
	p := &hookFakeProvider{reply: "I would allow this because it looks fine."}
	ev := NewModelHookEvaluator(hookSettings(p))

	if _, err := ev.Evaluate(context.Background(), hooks.HookConfig{Type: "prompt", Prompt: "check"}, hooks.HookInput{}); err == nil {
		t.Fatal("expected error for non-JSON answer")
	}
}

func TestModelHookEvaluatorStreamErrorFails(t *testing.T) {
	p := &hookFakeProvider{stop: agentcore.StopReasonError, errText: "rate limited"}
	ev := NewModelHookEvaluator(hookSettings(p))

	_, err := ev.Evaluate(context.Background(), hooks.HookConfig{Type: "prompt", Prompt: "check"}, hooks.HookInput{})
	if err == nil || !strings.Contains(err.Error(), "rate limited") {
		t.Fatalf("err = %v, want rate limited failure", err)
	}
}

func TestModelHookEvaluatorBuildErrorFails(t *testing.T) {
	p := &hookFakeProvider{buildErr: errors.New("bad model id")}
	ev := NewModelHookEvaluator(hookSettings(p))

	if _, err := ev.Evaluate(context.Background(), hooks.HookConfig{Type: "prompt", Prompt: "check"}, hooks.HookInput{}); err == nil {
		t.Fatal("expected error for build failure")
	}
}

func TestModelHookEvaluatorAgentRunsSubAgent(t *testing.T) {
	p := &hookFakeProvider{reply: `{"decision":"block","reason":"workspace is dirty"}`}
	ev := NewModelHookEvaluator(hookSettings(p))

	out, err := ev.Evaluate(context.Background(), hooks.HookConfig{Type: "agent", Prompt: "inspect the workspace"}, hooks.HookInput{EventType: "Stop"})
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if out.Decision != "block" || out.Reason != "workspace is dirty" {
		t.Fatalf("output = %+v, want block", out)
	}
	if p.calls == 0 {
		t.Fatal("agent hook never called the provider")
	}
}

func TestModelHookEvaluatorMissingSettingsOrProvider(t *testing.T) {
	t.Run("nil settings", func(t *testing.T) {
		ev := NewModelHookEvaluator(nil)
		if _, err := ev.Evaluate(context.Background(), hooks.HookConfig{Type: "prompt", Prompt: "x"}, hooks.HookInput{}); err == nil {
			t.Fatal("expected error")
		}
	})
	t.Run("nil provider", func(t *testing.T) {
		ev := NewModelHookEvaluator(func() HookModelSettings { return HookModelSettings{Model: "m"} })
		if _, err := ev.Evaluate(context.Background(), hooks.HookConfig{Type: "prompt", Prompt: "x"}, hooks.HookInput{}); err == nil {
			t.Fatal("expected error")
		}
	})
	t.Run("empty model", func(t *testing.T) {
		ev := NewModelHookEvaluator(func() HookModelSettings {
			return HookModelSettings{Provider: &hookFakeProvider{}}
		})
		if _, err := ev.Evaluate(context.Background(), hooks.HookConfig{Type: "prompt", Prompt: "x"}, hooks.HookInput{}); err == nil {
			t.Fatal("expected error")
		}
	})
}

// TestInstallModelEvaluatorEndToEnd proves the seam: a dispatcher with an
// installed model evaluator turns a "prompt" hook's JSON answer into a real
// block decision for the rest of the pipeline.
func TestInstallModelEvaluatorEndToEnd(t *testing.T) {
	p := &hookFakeProvider{reply: `{"decision":"block","reason":"policy says no"}`}
	set := hooks.HookSet{
		"PreToolUse": {{Matcher: "bash", Hooks: []hooks.HookConfig{{Type: "prompt", Prompt: "vet this command"}}}},
	}
	d := hooks.NewDispatcher(set, t.TempDir(), nil)
	InstallModelEvaluator(d, hookSettings(p))

	dec := d.Dispatch(context.Background(), "PreToolUse", "bash", hooks.HookInput{EventType: "PreToolUse", ToolName: "bash"})
	if !dec.Block || dec.Reason != "policy says no" {
		t.Fatalf("decision = %+v, want block", dec)
	}

	// A nil dispatcher must be a safe no-op.
	InstallModelEvaluator(nil, hookSettings(p))
}

// TestInstallModelEvaluatorLiveSettings verifies Settings is dereferenced per
// evaluation: a /model switch between two hooks changes the model the second
// evaluation runs on.
func TestInstallModelEvaluatorLiveSettings(t *testing.T) {
	p := &hookFakeProvider{reply: `{"decision":"approve"}`}
	model := "first-model"
	ev := NewModelHookEvaluator(func() HookModelSettings {
		return HookModelSettings{Model: model, ProviderName: "fake", Provider: p}
	})

	if _, err := ev.Evaluate(context.Background(), hooks.HookConfig{Type: "prompt", Prompt: "x"}, hooks.HookInput{}); err != nil {
		t.Fatalf("first evaluate: %v", err)
	}
	if p.lastReq.Model != "first-model" {
		t.Fatalf("first model = %q", p.lastReq.Model)
	}
	model = "second-model"
	if _, err := ev.Evaluate(context.Background(), hooks.HookConfig{Type: "prompt", Prompt: "x"}, hooks.HookInput{}); err != nil {
		t.Fatalf("second evaluate: %v", err)
	}
	if p.lastReq.Model != "second-model" {
		t.Fatalf("second model = %q, want live switch", p.lastReq.Model)
	}
}
