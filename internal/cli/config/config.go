// Package config implements pigo's optional user config file at
// ~/.config/pigo/config.toml (honoring $XDG_CONFIG_HOME when set) plus the
// provider-agnostic base-url env-var name derivation. Values in the file
// replace pigo's built-in defaults, but an explicit command-line flag always
// wins over the file:
//
//	command-line flag > config.toml > built-in default
//
// A missing file is not an error (defaults apply); a malformed file is surfaced
// to the caller so it can warn rather than silently ignore user intent.
//
// The package is intentionally free of any cliOptions/run-assembly concern: it
// only loads and decodes the file and derives env-var names. Overlaying a
// FileConfig onto the parsed CLI options lives in cmd/pigo, alongside the
// options struct it mutates.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/smallnest/pigo/internal/hooks"
)

// FileConfig is the on-disk shape of config.toml. Every field is optional; an
// absent (zero-value) field leaves the corresponding default/flag untouched.
// Keys are snake_case to read naturally in TOML.
type FileConfig struct {
	Model   string `toml:"model"`
	BaseURL string `toml:"base_url"`
	APIKey  string `toml:"api_key"`
	// Credential is a named credential REFERENCE (issue #568): the literal key
	// lives in $PIGO_HOME/.credentials.yaml (mode 0600) under this name, and
	// config.toml carries only the name. It resolves to the API-key tier, below
	// an explicit --api-key flag. Empty means no reference.
	Credential string `toml:"credential"`
	Protocol   string `toml:"protocol"`
	Provider   string `toml:"provider"`
	Connection string `toml:"connection"`
	// Providers contains named provider profiles. A profile keeps provider,
	// model, endpoint, protocol, and credential settings together so users can
	// switch vendors by changing one provider name.
	Providers     map[string]ProviderProfile  `toml:"providers"`
	Connections   map[string]ConnectionConfig `toml:"connections"`
	ThinkingLevel string                      `toml:"thinking_level"`
	OutputFormat  string                      `toml:"output_format"`
	// Theme selects the interactive TUI palette (default|dark|light|
	// high-contrast). Empty means the built-in default.
	Theme string `toml:"theme"`
	// ShowThinking controls whether model thinking/reasoning blocks are shown
	// in the TUI transcript. Absent means true.
	ShowThinking *bool `toml:"show_thinking"`
	// ShowToolCalls controls whether TUI tool-call cards and tool activity are
	// shown in the transcript. Absent means true.
	ShowToolCalls *bool `toml:"show_tool_calls"`
	// PredictPrompt enables prefilling the TUI input with a predicted next user
	// prompt after each completed response. Absent means false.
	PredictPrompt *bool  `toml:"predict_prompt"`
	NoTools       bool   `toml:"no_tools"`
	NoSkills      bool   `toml:"no_skills"`
	Approve       bool   `toml:"approve"`
	SystemPrompt  string `toml:"system_prompt"`
	// ToolProfile selects a named tool preset (full|coding|minimal|bash-only).
	// Empty means full (no restriction). AllowedTools overrides the preset allow
	// list; DisallowedTools always applies on top (fail-closed).
	ToolProfile string `toml:"tool_profile"`
	// AllowedTools and DisallowedTools are the tool-level admission boundary:
	// the config-file tier of --allowed-tools / --disallowed-tools. Names match
	// case-insensitively and DisallowedTools wins when a name appears in both.
	// A CLI flag replaces the file value wholesale rather than merging with it,
	// so passing --allowed-tools can widen a boundary the file narrowed.
	AllowedTools    []string `toml:"allowed_tools"`
	DisallowedTools []string `toml:"disallowed_tools"`
	// Prompts is the config.toml `prompts` array: paths (files or dirs) to load
	// prompt templates from at the settings tier (mirrors pi's settings prompts).
	Prompts []string `toml:"prompts"`
	// Memory, Checkpoint, and Compaction are nested TOML tables for the
	// persistent-memory / infinite-context feature. They are pure config
	// plumbing here; defaults/parsing live in memory.go (Resolve* helpers) and
	// the overlay into runtime options lives in cmd/pigo. See
	// tasks/spec-persistent-memory-infinite-context.md §3/§4/§5.2.
	Memory     MemoryConfig     `toml:"memory"`
	Checkpoint CheckpointConfig `toml:"checkpoint"`
	Compaction CompactionConfig `toml:"compaction"`
	// Dream is the [dream] TOML table for the /dream memory-consolidation
	// feature. Pure config plumbing here; defaults/normalization live in
	// internal/dream (Config). See tasks/spec-dream-memory-consolidation.md
	// §3.3.
	Dream DreamConfig `toml:"dream"`
	// Recap is the [recap] TOML table. Automatic recap is enabled unless
	// enabled = false is set explicitly; manual /recap always works.
	Recap RecapConfig `toml:"recap"`
	// StatusLine configures the TUI's external bottom status line command.
	StatusLine StatusLineConfig `toml:"status_line"`
	// Swarm configures the /swarm multi-agent coordinator and worker LLM aliases.
	Swarm SwarmConfig `toml:"swarm"`
	// Hooks is the [hooks] TOML table: lifecycle hooks keyed by event type, the
	// same shape as the config.json `hooks` field (append-merged, never
	// overridden). Global config.toml hooks always apply; project-layer hooks
	// stay in .pigo/config.json behind the trust gate, so a checked-out repo
	// cannot run commands from an untrusted directory. See internal/hooks.
	Hooks hooks.HookSet `toml:"hooks"`
	// Semantic, Workspace, and Review configure the optional v2 verification,
	// semantic context, and recoverable workspace subsystems.
	// All default to disabled/direct for zero overhead when unset.
	Semantic  SemanticConfig  `toml:"semantic"`
	Workspace WorkspaceConfig `toml:"workspace"`
	Review    ReviewConfig    `toml:"review"`
}

// SwarmConfig is the [swarm] TOML table configuring default worker LLM
// selection, concurrency, and reusable model aliases.
type SwarmConfig struct {
	// DefaultModel is the default model/connection/alias used by swarm workers
	// when a spawn call does not specify one explicitly. Empty inherits parent.
	DefaultModel string `toml:"default_model"`
	// MaxWorkers caps concurrent swarm workers and task sub-agents. Non-positive
	// values fall back to PIGO_MAX_SUBAGENTS / DefaultMaxSubagents (4).
	MaxWorkers int `toml:"max_workers"`
	// Models maps short role/tier aliases (e.g. "fast", "coder", "reviewer") to
	// concrete model specs (model id, connection name, connection:model, or
	// "<spec> @<effort>").
	Models map[string]string `toml:"models"`
}

// ModelConfig stores connection-local metadata for one model. Metadata is
// optional and augments the provider catalog when a gateway does not publish
// reliable limits.
type ModelConfig struct {
	ContextWindow   int    `toml:"context_window"`
	MaxOutputTokens int    `toml:"max_output_tokens"`
	ReasoningEffort string `toml:"reasoning_effort"`
	ServiceTier     string `toml:"service_tier"`
}

// ConnectionConfig is a named user connection. It owns transport selection,
// endpoint, credentials, default model, and model-specific metadata.
type ConnectionConfig struct {
	Provider   string                 `toml:"provider"`
	Model      string                 `toml:"model"`
	BaseURL    string                 `toml:"base_url"`
	Protocol   string                 `toml:"protocol"`
	APIKey     string                 `toml:"api_key"`
	APIKeyEnv  string                 `toml:"api_key_env"`
	Credential string                 `toml:"credential"`
	Models     map[string]ModelConfig `toml:"models"`
}

// ProviderProfile is a named provider configuration. Provider may name a
// built-in provider from the registry. When it is empty, the profile name is
// used for built-in lookup and otherwise the profile is treated as a custom
// OpenAI- or Anthropic-compatible endpoint.
type ProviderProfile struct {
	Provider   string `toml:"provider"`
	Model      string `toml:"model"`
	BaseURL    string `toml:"base_url"`
	Protocol   string `toml:"protocol"`
	APIKey     string `toml:"api_key"`
	APIKeyEnv  string `toml:"api_key_env"`
	Credential string `toml:"credential"`
}

// ConnectionProfiles returns the canonical named connections. Legacy
// [providers.<name>] entries are converted when a connection with the same
// name is absent.
func (c FileConfig) ConnectionProfiles() map[string]ConnectionConfig {
	out := make(map[string]ConnectionConfig, len(c.Connections)+len(c.Providers))
	for name, connection := range c.Connections {
		out[name] = connection
	}
	for name, profile := range c.Providers {
		if _, exists := out[name]; exists {
			continue
		}
		out[name] = ConnectionConfig{
			Provider:   profile.Provider,
			Model:      profile.Model,
			BaseURL:    profile.BaseURL,
			Protocol:   profile.Protocol,
			APIKey:     profile.APIKey,
			APIKeyEnv:  profile.APIKeyEnv,
			Credential: profile.Credential,
		}
	}
	return out
}

// ConnectionModel returns model-specific metadata from a named connection.
func (c FileConfig) ConnectionModel(connection, model string) (ModelConfig, bool) {
	profiles := c.ConnectionProfiles()
	profile, ok := profiles[connection]
	if !ok {
		return ModelConfig{}, false
	}
	metadata, ok := profile.Models[model]
	return metadata, ok
}

// DreamConfig is the [dream] TOML table for /dream memory consolidation.
// Enabled is a pointer so an absent key (nil) is distinguishable from an
// explicit false: nil is treated as true, only enabled = false disables
// auto-trigger. IntervalDays and RecentSessions use zero as "apply default"
// (7 and 20 respectively); normalization lives in dream.Config. Model
// optionally overrides the LLM used by `pigo --dream` (empty inherits the main
// session model).
type DreamConfig struct {
	Enabled        *bool  `toml:"enabled"`
	IntervalDays   int    `toml:"interval_days"`
	RecentSessions int    `toml:"recent_sessions"`
	Model          string `toml:"model"`
}

// StatusLineConfig is the [status_line] TOML table. When type is empty or
// "command" and command is non-empty, the TUI runs command through the shell and
// renders its stdout as the bottom status line. RefreshMs and TimeoutMs are
// optional millisecond overrides; non-positive values use the defaults.
type StatusLineConfig struct {
	Type      string `toml:"type"`
	Command   string `toml:"command"`
	RefreshMs int    `toml:"refresh_ms"`
	TimeoutMs int    `toml:"timeout_ms"`
}

const (
	defaultStatusLineRefreshMs = 2000
	defaultStatusLineTimeoutMs = 5000
)

// Enabled reports whether the status line command should run.
func (c StatusLineConfig) Enabled() bool {
	t := strings.ToLower(strings.TrimSpace(c.Type))
	return (t == "" || t == "command") && strings.TrimSpace(c.Command) != ""
}

// EffectiveCommand returns the trimmed command to run, or "" when disabled.
func (c StatusLineConfig) EffectiveCommand() string {
	if !c.Enabled() {
		return ""
	}
	return strings.TrimSpace(c.Command)
}

// RefreshInterval returns how often the command is re-run.
func (c StatusLineConfig) RefreshInterval() time.Duration {
	ms := c.RefreshMs
	if ms <= 0 {
		ms = defaultStatusLineRefreshMs
	}
	return time.Duration(ms) * time.Millisecond
}

// Timeout returns the per-invocation timeout for the command.
func (c StatusLineConfig) Timeout() time.Duration {
	ms := c.TimeoutMs
	if ms <= 0 {
		ms = defaultStatusLineTimeoutMs
	}
	return time.Duration(ms) * time.Millisecond
}

// DefaultRecapIdleSeconds is how long the model must stay idle after a finished
// turn before an automatic recap is requested, unless [recap] idle_seconds
// overrides it.
const DefaultRecapIdleSeconds = 60

// RecapConfig is the [recap] TOML table for automatic session recaps.
// Enabled is a pointer so an absent key (nil) stays distinct from an explicit
// false: nil is treated as true, only enabled = false turns auto-recap off.
// IdleSeconds debounces the trigger: automatic recaps only run once a finished
// turn has sat idle that long, so typing the next prompt right away does not
// spend a provider request.
type RecapConfig struct {
	Enabled     *bool `toml:"enabled"`
	IdleSeconds *int  `toml:"idle_seconds"`
}

// IsEnabled reports whether automatic recap is enabled. An absent value
// defaults to true.
func (c RecapConfig) IsEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

// IdleDelay returns how long the model must stay idle after a finished turn
// before an automatic recap is requested. An absent or non-positive
// idle_seconds falls back to DefaultRecapIdleSeconds.
func (c RecapConfig) IdleDelay() time.Duration {
	secs := DefaultRecapIdleSeconds
	if c.IdleSeconds != nil && *c.IdleSeconds > 0 {
		secs = *c.IdleSeconds
	}
	return time.Duration(secs) * time.Second
}

// IsShowThinking reports whether thinking/reasoning blocks should be displayed.
// An absent value defaults to true.
func (c FileConfig) IsShowThinking() bool {
	return c.ShowThinking == nil || *c.ShowThinking
}

// IsShowToolCalls reports whether TUI tool-call cards/activity should be
// displayed. An absent value defaults to true.
func (c FileConfig) IsShowToolCalls() bool {
	return c.ShowToolCalls == nil || *c.ShowToolCalls
}

// IsPredictPrompt reports whether next-prompt prediction is enabled. An absent
// value defaults to false.
func (c FileConfig) IsPredictPrompt() bool {
	return c.PredictPrompt != nil && *c.PredictPrompt
}

// FileConfigPath returns the path to the user config file:
// $XDG_CONFIG_HOME/pigo/config.toml, or ~/.config/pigo/config.toml by default.
// It returns "" when neither can be resolved, so the caller treats the file as
// absent.
func FileConfigPath() string {
	if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
		return filepath.Join(dir, "pigo", "config.toml")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".config", "pigo", "config.toml")
}

// LoadFileConfig reads and decodes config.toml. A missing file (or an empty
// path) returns a zero config with no error; a malformed file is an error.
func LoadFileConfig(path string) (FileConfig, error) {
	if path == "" {
		return FileConfig{}, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return FileConfig{}, nil
		}
		return FileConfig{}, fmt.Errorf("read config %s: %w", path, err)
	}
	var cfg FileConfig
	if err := toml.Unmarshal(data, &cfg); err != nil {
		return FileConfig{}, fmt.Errorf("parse config %s: %w", path, err)
	}
	return cfg, nil
}

// GenericBaseURLEnvVar derives the generic base-url override env var name for a
// provider: the provider name uppercased with hyphens rewritten to underscores,
// suffixed with _BASE_URL. For example "zai-coding-cn" → "ZAI_CODING_CN_BASE_URL"
// and "deepseek" → "DEEPSEEK_BASE_URL". An empty provider name yields "".
//
// It lives here (not with ResolveBaseURL) because it is a pure name derivation
// with no dependency on the provider registry — the provider-agnostic part of
// base-url resolution. ResolveBaseURL itself lives in internal/provider.
func GenericBaseURLEnvVar(providerName string) string {
	n := strings.TrimSpace(providerName)
	if n == "" {
		return ""
	}
	n = strings.ReplaceAll(n, "-", "_")
	return strings.ToUpper(n) + "_BASE_URL"
}
