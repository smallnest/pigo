package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/cli/run"
	"github.com/smallnest/pigo/internal/provider"
	"github.com/smallnest/pigo/internal/runtime"
)

// Session is a single, stateful pigo agent conversation. Create one with New,
// drive it with Prompt or Stream, and release its resources with Close. The
// conversation history accumulates across calls, so follow-up prompts see the
// earlier exchange; call Reset to start over on the same session.
//
// A Session is not safe for concurrent use. Drive it from a single goroutine, or
// give each goroutine its own Session.
type Session struct {
	env      run.Env
	runCfg   runtime.RunConfig
	agentCtx *agentcore.AgentContext
	model    string
}

// New builds a Session from the given options. It resolves the provider and
// credentials, assembles the tool set, and validates the tool policy and
// thinking level up front, so a configuration mistake (an unknown tool name, an
// invalid thinking level, an unresolvable provider) is returned here rather than
// surfacing on the first Prompt.
//
// No network call is made by New: the provider is only contacted when you call
// Prompt or Stream. This makes New cheap and safe to use in tests.
//
// See the package documentation for the default tool, skill, and memory
// behavior — in particular, that tools are enabled and auto-executed by default.
func New(opts ...Option) (*Session, error) {
	c := config{model: "openrouter/free"}
	for _, o := range opts {
		o(&c)
	}

	// Validate thinking directly without reading host ~/.pigo/config.json or
	// PIGO_THINKING_LEVEL so embedded SDK sessions remain hermetic by default.
	thinking, err := parseSDKThinkingLevel(c.thinking)
	if err != nil {
		return nil, err
	}

	// One ToolPolicy value carries both lists so they cannot be swapped; deny
	// always wins over allow inside run.ApplyToolPolicy.
	policy := run.NewToolPolicy(c.allowedTools, c.disallowedTools)

	// Resolve the session working directory up front: an explicit WithWorkingDir
	// is normalized to an absolute path and validated to be an existing
	// directory, so a configuration mistake fails here rather than surfacing as
	// a tool error on the first Prompt. Empty keeps the process working
	// directory (setupEnv falls back to os.Getwd).
	workingDir, err := resolveWorkingDir(c.workingDir)
	if err != nil {
		return nil, err
	}

	// SetupEnvHermetic resolves the provider, assembles the (policy-filtered)
	// tool set, builds the system prompt, and skips ambient plugin discovery
	// from ~/.pigo/plugins so embedded sessions stay hermetic.
	env, err := run.SetupEnvHermetic(
		c.model, c.baseURL, c.protocol, c.provider, c.apiKey,
		c.noTools, !c.skills, c.systemPrompt, c.appendSystemPrompt, c.memory, policy,
		workingDir,
	)
	if err != nil {
		return nil, err
	}

	allTools, err := adaptCustomTools(c.customTools, env.Tools)
	if err != nil {
		if env.Plugins != nil {
			_ = env.Plugins.Close()
		}
		if env.Memory != nil {
			_ = env.Memory.Close()
		}
		return nil, err
	}
	env.Tools = allTools

	// Resolve the API key by provider name: an explicit WithAPIKey overrides the
	// provider's environment variable. The key is held only in the credential
	// store and never logged.
	creds := provider.NewCredentialStore(nil)
	if c.apiKey != "" {
		creds.SetOverride(env.ProviderName, c.apiKey)
	}

	runCfg := run.NewConfig(
		c.model, env.ProviderName, thinking, env.Provider, creds,
		run.ToolRegistry(env.Tools), run.RemindersForEnv(env.Tools, env.Memory), env.Schedule,
	)

	return &Session{
		env:    env,
		runCfg: runCfg,
		agentCtx: &agentcore.AgentContext{
			SystemPrompt: env.SysPrompt,
			Tools:        env.Tools,
		},
		model: c.model,
	}, nil
}

// resolveWorkingDir validates an explicit WithWorkingDir value: the path must
// exist and be a directory, and is returned as the canonical physical path
// (absolute, symlinks resolved) so tool roots and the system prompt agree with
// what the OS reports — os.Getwd, the source of the CLI's root, resolves
// symlinks, and resolveWithin compares physical forms. An empty value means
// "process working directory" and passes through untouched.
func resolveWorkingDir(dir string) (string, error) {
	if dir == "" {
		return "", nil
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolve working directory %q: %w", dir, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("working directory %q: %w", dir, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("working directory %q is not a directory", dir)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	return abs, nil
}

func structuredStreamHandler(onEvent func(Event)) runtime.StreamHandler {
	if onEvent == nil {
		return runtime.StreamHandler{}
	}
	mapper := &eventMapper{emit: onEvent}
	return runtime.StreamHandler{OnEvent: mapper.handle}
}

// Prompt sends one user message, runs the agent loop to completion (executing
// any tool calls the model makes along the way), and returns the assistant's
// final text. The exchange is appended to the session history so later prompts
// have this context.
func (s *Session) Prompt(ctx context.Context, prompt string) (string, error) {
	return s.Stream(ctx, prompt, nil)
}

// Stream is Prompt with incremental output: onText, if non-nil, is called with
// each chunk of assistant text as it arrives, and the complete final text is
// also returned. Tool calls still run automatically between text chunks. A nil
// onText makes Stream behave exactly like Prompt.
func (s *Session) Stream(ctx context.Context, prompt string, onText func(string)) (string, error) {
	return s.run(ctx, prompt, runtime.StreamHandler{OnText: onText})
}

// StreamEvents is Prompt with stable structured events. onEvent, if non-nil,
// receives message/thinking deltas, tool execution lifecycle events, message
// completion, and usage in agent-loop order. The complete final assistant text
// is also returned. A nil onEvent behaves exactly like Prompt.
func (s *Session) StreamEvents(ctx context.Context, prompt string, onEvent func(Event)) (string, error) {
	return s.run(ctx, prompt, structuredStreamHandler(onEvent))
}

func (s *Session) run(ctx context.Context, prompt string, handler runtime.StreamHandler) (string, error) {
	// The loop expects the initiating user message already appended; it then
	// mutates agentCtx.Messages in place (assistant + tool results), which is
	// what carries the conversation forward across calls.
	s.agentCtx.Messages = append(s.agentCtx.Messages, agentcore.UserMessage{
		RoleField: agentcore.RoleUser,
		Content:   agentcore.ContentList{agentcore.NewTextContent(prompt)},
	})

	stream := runtime.StartRun(ctx, s.agentCtx, s.runCfg)
	final, err := runtime.DrainStream(ctx, stream, handler)
	if err != nil {
		return "", err
	}
	if final == nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", nil
	}
	switch final.StopReason {
	case agentcore.StopReasonError:
		msg := final.ErrorMessage
		if msg == "" {
			msg = agentcore.ContentToText(final.Content)
		}
		if msg == "" {
			msg = "model request failed"
		}
		return "", fmt.Errorf("pigo: %s", msg)
	case agentcore.StopReasonAborted:
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if final.ErrorMessage != "" {
			return "", fmt.Errorf("pigo: %s", final.ErrorMessage)
		}
		return "", errors.New("pigo: run aborted")
	default:
		if ctx.Err() != nil && final.StopReason != agentcore.StopReasonEndTurn && final.StopReason != agentcore.StopReasonLength {
			return "", ctx.Err()
		}
	}
	return agentcore.ContentToText(final.Content), nil
}

func parseSDKThinkingLevel(raw string) (agentcore.ThinkingLevel, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return agentcore.ThinkingMedium, nil
	}
	level := agentcore.ThinkingLevel(v)
	switch level {
	case agentcore.ThinkingOff, agentcore.ThinkingMinimal, agentcore.ThinkingLow,
		agentcore.ThinkingMedium, agentcore.ThinkingHigh, agentcore.ThinkingXHigh, agentcore.ThinkingMax:
		return level, nil
	default:
		return "", fmt.Errorf("agent: invalid thinking level %q", v)
	}
}

// Reset clears the conversation history, so the next Prompt starts a fresh
// exchange. The provider, tool set, and system prompt are unchanged.
func (s *Session) Reset() {
	s.agentCtx.Messages = nil
}

// ToolNames returns the names of the tools available to this session, in the
// order they are advertised to the model. It reflects both the applied built-in
// tool policy and explicitly registered custom tools. A WithoutTools session is
// empty unless WithCustomTools supplied an explicit custom set.
func (s *Session) ToolNames() []string {
	names := make([]string, len(s.env.Tools))
	for i, t := range s.env.Tools {
		names[i] = t.Name()
	}
	return names
}

// Model returns the model id the session was created with.
func (s *Session) Model() string { return s.model }

// WorkingDir returns the session's working directory: the root of the built-in
// file tools' workspace, the bash working directory, and the anchor of the
// system prompt's Environment block. It is the process working directory unless
// [WithWorkingDir] set it, in which case it is the canonical (symlink-resolved)
// form of the given directory.
func (s *Session) WorkingDir() string { return s.env.Cwd }

// Provider returns the resolved provider name (e.g. "anthropic", "openrouter"),
// which is inferred from the model id unless WithProvider was set.
func (s *Session) Provider() string { return s.env.ProviderName }

// Close releases resources held by the session: any loaded plugin manager and
// the persistent memory store (when WithMemory was used). It is safe to call
// once, and safe to call on a session that holds neither. After Close the
// session must not be used again.
func (s *Session) Close() error {
	var firstErr error
	if jobs := run.BashJobStoreFromTools(s.env.Tools); jobs != nil {
		jobs.KillAll()
	}
	if s.env.Plugins != nil {
		if err := s.env.Plugins.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if s.env.Memory != nil {
		if err := s.env.Memory.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
