package config

import (
	"fmt"
	"strings"
)

// SemanticConfig is the [semantic] TOML table controlling the optional
// task-aware semantic context engine (docs/design-semantic-sandbox-review.md §5).
// Enabled is nil when absent, defaulting to false (zero-overhead off-path).
type SemanticConfig struct {
	Enabled *bool `toml:"enabled"`
}

// WorkspaceConfig is the [workspace] TOML table selecting how candidate edits
// are isolated. Mode is "" (default "direct"), "direct", or "worktree".
type WorkspaceConfig struct {
	Mode string `toml:"mode"`
}

// ReviewConfig is the [review] TOML table controlling automatic delivery
// verification of affected projects before finishing edits.
type ReviewConfig struct {
	Adaptive        bool   `toml:"adaptive"`
	Learn           bool   `toml:"learn"`
	AgentConnection string `toml:"agent_connection"`
	Enabled         *bool  `toml:"enabled"`
	Level           string `toml:"level"`
}

// Valid workspace modes and review levels.
const (
	WorkspaceModeDirect   = "direct"
	WorkspaceModeWorktree = "worktree"

	ReviewLevelMinimal  = "minimal"
	ReviewLevelStandard = "standard"
	ReviewLevelThorough = "thorough"
)

// ResolvedFeatures is the normalized, validated feature-flag state frozen at
// task/session startup.
type ResolvedFeatures struct {
	ReviewAdaptive, ReviewLearn bool
	SemanticEnabled             bool
	WorkspaceMode               string
	ReviewEnabled               bool
	ReviewAgentConnection       string
	ReviewLevel                 string
}

// DefaultResolvedFeatures returns the zero-overhead default feature set with
// every new subsystem disabled.
func DefaultResolvedFeatures() ResolvedFeatures {
	return ResolvedFeatures{
		SemanticEnabled: false,
		WorkspaceMode:   WorkspaceModeDirect,
		ReviewEnabled:   false,
		ReviewLevel:     ReviewLevelStandard,
	}
}

// IsEnabled reports whether semantic context tools are enabled.
func (c SemanticConfig) IsEnabled() bool {
	return c.Enabled != nil && *c.Enabled
}

// IsEnabled reports whether the automatic delivery verification gate is enabled.
func (c ReviewConfig) IsEnabled() bool {
	return c.Enabled != nil && *c.Enabled
}

// ResolveFeatures normalizes and validates the [semantic], [workspace], and
// [review] tables. Invalid enum values return an error.
func (c FileConfig) ResolveFeatures() (ResolvedFeatures, error) {
	f := DefaultResolvedFeatures()
	f.SemanticEnabled = c.Semantic.IsEnabled()

	if mode := strings.ToLower(strings.TrimSpace(c.Workspace.Mode)); mode != "" {
		switch mode {
		case WorkspaceModeDirect, WorkspaceModeWorktree:
			f.WorkspaceMode = mode
		default:
			return ResolvedFeatures{}, fmt.Errorf("invalid workspace.mode %q (want %s|%s)", c.Workspace.Mode, WorkspaceModeDirect, WorkspaceModeWorktree)
		}
	}

	f.ReviewEnabled = c.Review.IsEnabled()
	f.ReviewAdaptive, f.ReviewLearn = c.Review.Adaptive, c.Review.Learn
	f.ReviewAgentConnection = strings.TrimSpace(c.Review.AgentConnection)
	if level := strings.ToLower(strings.TrimSpace(c.Review.Level)); level != "" {
		switch level {
		case ReviewLevelMinimal, ReviewLevelStandard, ReviewLevelThorough:
			f.ReviewLevel = level
		default:
			return ResolvedFeatures{}, fmt.Errorf("invalid review.level %q (want %s|%s|%s)", c.Review.Level, ReviewLevelMinimal, ReviewLevelStandard, ReviewLevelThorough)
		}
	}

	if err := f.Validate(); err != nil {
		return ResolvedFeatures{}, err
	}
	return f, nil
}

// Validate enforces enum bounds for resolved features.
func (f ResolvedFeatures) Validate() error {
	switch f.WorkspaceMode {
	case WorkspaceModeDirect, WorkspaceModeWorktree:
	default:
		return fmt.Errorf("invalid workspace.mode %q (want %s|%s)", f.WorkspaceMode, WorkspaceModeDirect, WorkspaceModeWorktree)
	}
	switch f.ReviewLevel {
	case ReviewLevelMinimal, ReviewLevelStandard, ReviewLevelThorough:
	default:
		return fmt.Errorf("invalid review.level %q (want %s|%s|%s)", f.ReviewLevel, ReviewLevelMinimal, ReviewLevelStandard, ReviewLevelThorough)
	}
	return nil
}
