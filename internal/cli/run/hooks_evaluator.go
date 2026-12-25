// This file provides the cli-layer implementation of the hooks.Evaluator seam
// for model-backed hooks (type "prompt" and "agent").
//
//   - "prompt" hooks run ONE isolated provider completion over the hook's
//     instruction plus the event payload and parse the answer as a HookOutput.
//     No tools, no conversation history — cheap and deterministic.
//   - "agent" hooks run a sub-agent loop with the caller's tool set so the hook
//     can inspect the workspace (read a file, grep, run a check) before deciding.
//
// Both share the same answer contract (a JSON decision object) and the same
// fail-open policy as command hooks: a model error or unparseable answer is
// warned about and skipped by the Dispatcher, never blocking the agent.
package run

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/agenttool"
	"github.com/smallnest/pigo/internal/hooks"
	"github.com/smallnest/pigo/internal/provider"
	"github.com/smallnest/pigo/internal/runtime"
)

// maxHookAnswerTokens caps the completion a prompt hook may produce: the answer
// is a small JSON object, so a long generation is always a mistake.
const maxHookAnswerTokens = 512

// HookModelSettings is the live model/tool binding a model-backed hook
// evaluation runs under. It is resolved at evaluation time (via
// ModelHookEvaluator.Settings) so a mid-session /model switch applies to the
// next hook evaluation, mirroring how the main loop reads live state per turn.
type HookModelSettings struct {
	Model           string
	ProviderName    string
	Provider        provider.Provider
	APIKey          string
	GetAPIKey       func(ctx context.Context, providerName string) string
	MaxOutputTokens int
	ServiceTier     string
	// ProjectDir is the working directory the agent-hook sub-agent runs in.
	ProjectDir string
	// Tools / Registry are the tool set an "agent" hook may use. Nil/empty means
	// the agent answers from the prompt alone (no tools).
	Tools    []agentcore.AgentTool
	Registry *agenttool.ToolRegistry
}

// ModelHookEvaluator implements hooks.Evaluator on top of the live session
// model. Settings is called on every evaluation so the evaluator never holds a
// stale provider after a /model switch.
type ModelHookEvaluator struct {
	Settings func() HookModelSettings
	// WarnLog receives non-fatal diagnostics (unused today; reserved so the
	// evaluator can surface a degraded configuration without failing a hook).
	WarnLog func(format string, args ...any)
}

// InstallModelEvaluator attaches the live-session model evaluator (for
// "prompt" and "agent" hooks) to d. A nil dispatcher is a no-op, and a nil
// settings callback leaves the evaluator installed but failing every evaluation
// (which the Dispatcher treats as fail-open), so callers can wire it
// unconditionally after building the dispatcher.
func InstallModelEvaluator(d *hooks.Dispatcher, settings func() HookModelSettings) {
	if d == nil {
		return
	}
	d.SetEvaluator(NewModelHookEvaluator(settings))
}

// NewModelHookEvaluator builds an evaluator over a live-settings callback. A
// nil callback yields an evaluator whose evaluations fail (fail-open upstream).
func NewModelHookEvaluator(settings func() HookModelSettings) *ModelHookEvaluator {
	return &ModelHookEvaluator{Settings: settings}
}

// Evaluate implements hooks.Evaluator. Both model-backed hook types run under
// the hook's own timeout, so a slow model or a runaway agent hook is bounded
// exactly like a hung command.
func (e *ModelHookEvaluator) Evaluate(ctx context.Context, h hooks.HookConfig, input hooks.HookInput) (hooks.HookOutput, error) {
	if e == nil || e.Settings == nil {
		return hooks.HookOutput{}, errors.New("model hook evaluator has no model settings")
	}
	s := e.Settings()
	if s.Provider == nil {
		return hooks.HookOutput{}, errors.New("model hook evaluator: no provider configured")
	}
	if strings.TrimSpace(s.Model) == "" {
		return hooks.HookOutput{}, errors.New("model hook evaluator: no model configured")
	}

	runCtx, cancel := context.WithTimeout(ctx, time.Duration(h.TimeoutSeconds())*time.Second)
	defer cancel()

	if h.EffectiveType() == hooks.AgentType {
		return e.evaluateAgent(runCtx, s, h, input)
	}
	return e.evaluatePrompt(runCtx, s, h, input)
}

// hookAnswerSystemPrompt is the shared instruction for model-backed hooks. It
// pins the exact JSON answer contract so the response parses deterministically
// and matches the command-hook stdout contract (HookOutput).
const hookAnswerSystemPrompt = `You are evaluating a lifecycle hook for a coding agent.
Decide how the agent should handle the event described by the user message and answer with ONLY a JSON object, no prose and no code fences.
The object may contain:
  "decision": "approve" to allow the event, or "block" to stop it;
  "reason": short explanation shown to the user when you block;
  "additionalContext": extra guidance to inject into the agent's context;
  "updatedInput": a replacement JSON object for the tool arguments (PreToolUse only).
Use "approve" unless the hook instruction clearly requires blocking.`

// hookUserMessage builds the user message for a model-backed hook: the hook's
// own instruction plus the same JSON event payload a command hook receives on
// stdin, so the two hook kinds see identical evidence.
func hookUserMessage(h hooks.HookConfig, input hooks.HookInput) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(h.Prompt))
	b.WriteString("\n\nEvent payload (JSON):\n")
	b.WriteString(hooks.MarshalHookInput(input))
	return b.String()
}

// evaluatePrompt runs a single tool-free completion and parses its answer.
func (e *ModelHookEvaluator) evaluatePrompt(ctx context.Context, s HookModelSettings, h hooks.HookConfig, input hooks.HookInput) (hooks.HookOutput, error) {
	maxTokens := maxHookAnswerTokens
	if s.MaxOutputTokens > 0 && s.MaxOutputTokens < maxTokens {
		maxTokens = s.MaxOutputTokens
	}
	extra := map[string]any{"max_tokens": maxTokens}
	if s.ServiceTier != "" {
		extra["service_tier"] = s.ServiceTier
	}
	apiKey := s.APIKey
	if s.GetAPIKey != nil {
		if k := s.GetAPIKey(ctx, s.ProviderName); k != "" {
			apiKey = k
		}
	}

	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := provider.StreamFnFromProvider(s.Provider)(streamCtx, s.Model, provider.LlmContext{
		SystemPrompt: hookAnswerSystemPrompt,
		Messages: agentcore.MessageList{
			agentcore.UserMessage{
				RoleField: agentcore.RoleUser,
				Content:   agentcore.ContentList{agentcore.NewTextContent(hookUserMessage(h, input))},
			},
		},
	}, provider.StreamConfig{
		APIKey:        apiKey,
		ThinkingLevel: agentcore.ThinkingOff,
		Extra:         extra,
	})
	if err != nil {
		return hooks.HookOutput{}, fmt.Errorf("build hook request: %w", err)
	}
	for range stream.Events() {
	}
	final, resErr := stream.Result(streamCtx)
	if resErr != nil {
		return hooks.HookOutput{}, fmt.Errorf("hook request: %w", resErr)
	}
	switch final.StopReason {
	case agentcore.StopReasonAborted:
		return hooks.HookOutput{}, fmt.Errorf("hook evaluation aborted: %s", final.ErrorMessage)
	case agentcore.StopReasonError:
		return hooks.HookOutput{}, fmt.Errorf("hook evaluation failed: %s", final.ErrorMessage)
	}

	text := agentcore.ContentToText(final.Content)
	out, ok := hooks.ParseModelOutput(text)
	if !ok {
		return hooks.HookOutput{}, fmt.Errorf("hook model answer was not a JSON decision: %s", compactOneLine(text, 120))
	}
	return out, nil
}

// evaluateAgent runs a sub-agent loop with the session's tool set so an agent
// hook can gather evidence before deciding. It reuses runtime.RunSubAgentOnce,
// the same core sub-agents and swarm workers use, and installs no hooks on the
// child run (a hook must never recursively trigger itself).
func (e *ModelHookEvaluator) evaluateAgent(ctx context.Context, s HookModelSettings, h hooks.HookConfig, input hooks.HookInput) (hooks.HookOutput, error) {
	runCfg := runtime.RunConfig{
		LoopConfig: runtime.LoopConfig{
			Model:         s.Model,
			Provider:      s.ProviderName,
			Stream:        provider.StreamFnFromProvider(s.Provider),
			APIKey:        s.APIKey,
			GetAPIKey:     s.GetAPIKey,
			ThinkingLevel: agentcore.ThinkingOff,
		},
	}
	if s.Registry != nil {
		runCfg.Batch.ToolExecutorConfig.Registry = s.Registry
	}
	text, err := runtime.RunSubAgentOnce(ctx, hookAnswerSystemPrompt, hookUserMessage(h, input), s.Tools, runCfg)
	if err != nil {
		return hooks.HookOutput{}, fmt.Errorf("agent hook failed: %w", err)
	}
	out, ok := hooks.ParseModelOutput(text)
	if !ok {
		return hooks.HookOutput{}, fmt.Errorf("agent hook answer was not a JSON decision: %s", compactOneLine(text, 120))
	}
	return out, nil
}
