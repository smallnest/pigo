package tui

import (
	"time"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/dream"
	"github.com/smallnest/pigo/internal/memory"
	"github.com/smallnest/pigo/internal/plugin"
	"github.com/smallnest/pigo/internal/provider"
	"github.com/smallnest/pigo/internal/review"
	"github.com/smallnest/pigo/internal/runtime"
	"github.com/smallnest/pigo/internal/swarm"
)

// Options carries the resolved run configuration into Run. It deliberately
// mirrors repl.Options (see internal/cli/repl/interactive.go) field-for-field so
// cmd/pigo's dispatch can map the same assembled environment to either path, and
// so downstream nodes can port the REPL's session/live/slash/trust wiring into
// the TUI without reshaping the entry seam. This skeleton node does not yet
// consume most fields — they are here to lock the contract.
type Options struct {
	Model        string
	ProviderName string
	Provider     provider.Provider
	// Connection is the named provider connection (if any) recorded on a fresh
	// session header.
	Connection string
	BaseURL    string
	APIKey     string
	Protocol   string
	// Name optionally names a fresh session (--name).
	Name string
	// Version is the running build version (main.version), shown in the startup
	// banner. Empty or "dev"/"unknown" renders as-is with no update hint.
	Version string
	// ThinkingLevel is the resolved reasoning-effort level (US-023): it seeds the
	// live run config so every turn requests it, until a control command changes
	// it.
	ThinkingLevel   agentcore.ThinkingLevel
	ContextWindow   int
	MaxOutputTokens int
	ServiceTier     string
	Tools            []agentcore.AgentTool
	SysPrompt        string
	SubagentResolver *swarm.LLMResolver

	// ResumeID, when non-empty, resumes an existing session: its messages seed
	// the context and replayed transcript. Otherwise a fresh session is created.
	ResumeID string
	// SessionID, when non-empty, is the id of a fresh session (--session-id).
	// It is ignored, and rejected as a conflict, when ResumeID is set.
	SessionID string

	// Approve, when true, grants the launch directory session trust before the
	// run so the first-launch trust prompt is skipped and side-effect tools run
	// without per-call confirmation (mirrors pi's --approve/-a).
	Approve bool
	// Skills is the pre-loaded skill set (loaded once by run.SetupEnv, shared with
	// prompt injection). Each is registered as a /skill-name command. Empty under
	// --no-skills, so nothing is registered.
	Skills []*runtime.Skill

	// Plugins holds the loaded plugin manager so the TUI can deliver lifecycle
	// events to subscribed plugins (US-017, #133). It may be nil (no plugins).
	Plugins *plugin.Manager

	// Memory is the live persistent-memory store (nil when disabled). Passed
	// directly so auto-recall works even when memory_search is hidden by a profile.
	Memory *memory.Store

	// Swarm is the swarm coordinator manager (nil when disabled or denied).
	// Passed directly so /swarm works under tool_profile presets and attaches
	// the swarm tool on demand.
	Swarm *swarm.Manager

	// ConfigPrompts holds prompt-template paths from the config.toml `prompts`
	// array (settings tier); each is a file or dir loaded non-recursively.
	ConfigPrompts []string
	// CliPrompts holds --prompt-template paths (CLI tier, repeatable).
	CliPrompts []string
	// NoPromptTemplates disables all prompt-template discovery (global, project,
	// settings, CLI); built-in slash commands are unaffected. Independent of
	// --no-skills.
	NoPromptTemplates bool

	// AutoRecap enables background session recaps after each finished turn.
	// cmd/pigo sets it from [recap] enabled (default true); manual /recap works
	// regardless.
	AutoRecap bool
	// AutoRecapIdle is how long the model must stay idle after a finished turn
	// before an automatic recap fires. cmd/pigo sets it from [recap]
	// idle_seconds; zero or negative falls back to
	// config.DefaultRecapIdleSeconds.
	AutoRecapIdle time.Duration

	// Theme selects the TUI palette: auto|dark|light|dark-colorblind|
	// light-colorblind|dark-ansi|light-ansi. cmd/pigo sets it from --theme or
	// config.toml; empty or unknown falls back to auto.
	Theme string

	// HideThinking suppresses model thinking/reasoning blocks in the transcript.
	// cmd/pigo sets it to !config.show_thinking (default false = show).
	HideThinking bool
	// HideToolCalls suppresses tool-call cards and tool activity in the
	// transcript. cmd/pigo sets it to !config.show_tool_calls (default false).
	HideToolCalls bool
	// PredictPrompt enables prefilling the input with a predicted next prompt
	// after each completed response. cmd/pigo sets it from config.toml
	// predict_prompt (default false).
	PredictPrompt bool

	// StatusLineCommand, when non-empty, runs through the shell with the
	// Claude Code statusline JSON on stdin and renders its stdout as the TUI
	// bottom bar instead of the built-in ribbon. cmd/pigo sets it from
	// config.toml [status_line].
	StatusLineCommand string
	// StatusLineRefresh and StatusLineTimeout control how often the external
	// command is re-run and how long one invocation may take.
	StatusLineRefresh time.Duration
	StatusLineTimeout time.Duration

	// Dream is the resolved [dream] configuration for startup background
	// consolidation, /dream status, and /memory.
	Dream dream.Config

	// DeliveryGate automatically verifies changed Go packages before a run finishes.
	DeliveryGate *review.DeliveryGate
}
