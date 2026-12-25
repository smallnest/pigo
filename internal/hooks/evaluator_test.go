package hooks

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

func TestHookConfigValidateModelBacked(t *testing.T) {
	tests := []struct {
		name    string
		h       HookConfig
		wantErr bool
	}{
		{"prompt ok", HookConfig{Type: "prompt", Prompt: "is this ok?"}, false},
		{"prompt empty", HookConfig{Type: "prompt", Prompt: "   "}, true},
		{"prompt missing", HookConfig{Type: "prompt"}, true},
		{"agent ok", HookConfig{Type: "agent", Prompt: "inspect and decide"}, false},
		{"agent empty", HookConfig{Type: "agent"}, true},
		{"command type keeps requiring command", HookConfig{Type: "command", Prompt: "x"}, true},
		{"unknown type still rejected", HookConfig{Type: "wasm", Prompt: "x"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.h.Validate()
			if (err != nil) != tt.wantErr {
				t.Fatalf("Validate() err = %v, wantErr = %v", err, tt.wantErr)
			}
		})
	}
}

func TestHookConfigEffectiveType(t *testing.T) {
	if got := (HookConfig{}).EffectiveType(); got != CommandType {
		t.Fatalf("empty type = %q, want %q", got, CommandType)
	}
	if got := (HookConfig{Type: " PROMPT "}).EffectiveType(); got != PromptType {
		t.Fatalf("padded upper type = %q, want %q", got, PromptType)
	}
	if got := (HookConfig{Type: "agent"}).EffectiveType(); got != AgentType {
		t.Fatalf("agent type = %q, want %q", got, AgentType)
	}
}

func TestParseModelOutput(t *testing.T) {
	tests := []struct {
		name    string
		text    string
		wantOK  bool
		wantBlk bool
		wantCtx string
		wantUpd string
		wantRsn string
	}{
		{
			name:    "plain json",
			text:    `{"decision":"block","reason":"dangerous"}`,
			wantOK:  true,
			wantBlk: true,
			wantRsn: "dangerous",
		},
		{
			name:    "fenced json",
			text:    "Sure, here is my decision:\n```json\n{\"decision\":\"block\",\"reason\":\"fenced\"}\n```\nThanks",
			wantOK:  true,
			wantBlk: true,
			wantRsn: "fenced",
		},
		{
			name:    "prose around object",
			text:    `I think it is safe. {"decision":"approve","additionalContext":"context here"} done.`,
			wantOK:  true,
			wantBlk: false,
			wantCtx: "context here",
		},
		{
			name:    "braces inside strings do not unbalance",
			text:    `{"decision":"block","reason":"uses {weird} braces"}`,
			wantOK:  true,
			wantRsn: "uses {weird} braces",
			wantBlk: true,
		},
		{
			name:    "updatedInput preserved",
			text:    `{"decision":"approve","updatedInput":{"command":"ls -la"}}`,
			wantOK:  true,
			wantUpd: `{"command":"ls -la"}`,
		},
		{
			name:   "no json at all",
			text:   "I would allow this.",
			wantOK: false,
		},
		{
			name:   "empty",
			text:   "   ",
			wantOK: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, ok := ParseModelOutput(tt.text)
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v (out=%+v)", ok, tt.wantOK, out)
			}
			if !ok {
				return
			}
			if out.blocks() != tt.wantBlk {
				t.Fatalf("blocks = %v, want %v", out.blocks(), tt.wantBlk)
			}
			if out.AdditionalContext != tt.wantCtx {
				t.Fatalf("AdditionalContext = %q, want %q", out.AdditionalContext, tt.wantCtx)
			}
			if string(out.UpdatedInput) != tt.wantUpd {
				t.Fatalf("UpdatedInput = %q, want %q", out.UpdatedInput, tt.wantUpd)
			}
			if out.Reason != tt.wantRsn {
				t.Fatalf("Reason = %q, want %q", out.Reason, tt.wantRsn)
			}
		})
	}
}

// recordingEvaluator records the hook it was asked to evaluate and returns the
// preset output/error.
type recordingEvaluator struct {
	calls int
	hook  HookConfig
	input HookInput
	out   HookOutput
	err   error
}

func (e *recordingEvaluator) Evaluate(ctx context.Context, h HookConfig, input HookInput) (HookOutput, error) {
	e.calls++
	e.hook = h
	e.input = input
	return e.out, e.err
}

func TestDispatchRoutesPromptHookToEvaluator(t *testing.T) {
	set := HookSet{
		"PreToolUse": {{Matcher: "bash", Hooks: []HookConfig{
			{Type: "prompt", Prompt: "is this command safe? must contain needle"},
		}}},
	}
	var warn bytes.Buffer
	d := NewDispatcher(set, t.TempDir(), &warn)
	ev := &recordingEvaluator{out: HookOutput{Decision: "block", Reason: "not safe"}}
	d.SetEvaluator(ev)

	dec := d.Dispatch(context.Background(), "PreToolUse", "bash", HookInput{EventType: "PreToolUse", ToolName: "bash"})
	if ev.calls != 1 {
		t.Fatalf("evaluator calls = %d, want 1", ev.calls)
	}
	if ev.hook.Prompt == "" || ev.hook.EffectiveType() != PromptType {
		t.Fatalf("evaluator got unexpected hook: %+v", ev.hook)
	}
	if !dec.Block || dec.Reason != "not safe" {
		t.Fatalf("decision = %+v, want block with reason", dec)
	}
	if warn.Len() != 0 {
		t.Fatalf("unexpected warning: %q", warn.String())
	}
}

func TestDispatchAgentHookUsesEvaluator(t *testing.T) {
	set := HookSet{
		"UserPromptSubmit": {{Hooks: []HookConfig{{Type: "agent", Prompt: "inspect workspace"}}}},
	}
	d := NewDispatcher(set, t.TempDir(), nil)
	ev := &recordingEvaluator{out: HookOutput{AdditionalContext: "agent context"}}
	d.SetEvaluator(ev)

	dec := d.Dispatch(context.Background(), "UserPromptSubmit", "", HookInput{EventType: "UserPromptSubmit", Prompt: "hi"})
	if ev.calls != 1 {
		t.Fatalf("evaluator calls = %d, want 1", ev.calls)
	}
	if dec.AdditionalContext != "agent context" {
		t.Fatalf("AdditionalContext = %q, want agent context", dec.AdditionalContext)
	}
}

func TestDispatchModelHookWithoutEvaluatorFailsOpen(t *testing.T) {
	set := HookSet{
		"PreToolUse": {{Hooks: []HookConfig{{Type: "prompt", Prompt: "decide"}}}},
	}
	var warn bytes.Buffer
	d := NewDispatcher(set, t.TempDir(), &warn)

	dec := d.Dispatch(context.Background(), "PreToolUse", "bash", HookInput{EventType: "PreToolUse"})
	if dec.Block {
		t.Fatal("prompt hook without evaluator must not block (fail-open)")
	}
	if !strings.Contains(warn.String(), "no model evaluator configured") {
		t.Fatalf("expected skip warning, got %q", warn.String())
	}
}

func TestDispatchModelHookErrorFailsOpen(t *testing.T) {
	set := HookSet{
		"PreToolUse": {{Hooks: []HookConfig{
			{Type: "prompt", Prompt: "decide"},
			{Type: "command", Command: `echo '{"additionalContext":"still ran"}'`},
		}}},
	}
	var warn bytes.Buffer
	d := NewDispatcher(set, t.TempDir(), &warn)
	d.SetEvaluator(&recordingEvaluator{err: errors.New("model down")})

	dec := d.Dispatch(context.Background(), "PreToolUse", "bash", HookInput{EventType: "PreToolUse"})
	if dec.Block {
		t.Fatal("failed model hook must not block")
	}
	if !strings.Contains(warn.String(), "model down") {
		t.Fatalf("expected failure warning, got %q", warn.String())
	}
}

func TestDispatcherNilSetEvaluatorNoPanic(t *testing.T) {
	var d *Dispatcher
	d.SetEvaluator(&recordingEvaluator{}) // nil receiver must be a no-op
}
