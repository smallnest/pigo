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

// SpeculateConfig is the [speculate] TOML table controlling manual /speculate
// dual-branch hypothesis-driven search. Enabling it requires
// workspace.mode = "worktree".
type SpeculateConfig struct {
	Enabled     *bool `toml:"enabled"`
	MaxBranches int   `toml:"max_branches"`
}

// ReviewConfig is the [review] TOML table controlling verifiable evidence
// collection and the /review decision view.
type ReviewConfig struct {
	Enabled *bool  `toml:"enabled"`
	Level   string `toml:"level"`
}

// Valid workspace modes and review levels.
const (
	WorkspaceModeDirect   = "direct"
	WorkspaceModeWorktree = "worktree"

	ReviewLevelMinimal  = "minimal"
	ReviewLevelStandard = "standard"
	ReviewLevelThorough = "thorough"

	DefaultMaxSpeculateBranches = 2
)

// ResolvedFeatures is the normalized, validated feature-flag state frozen at
// task/session startup.
type ResolvedFeatures struct {
	SemanticEnabled  bool
	WorkspaceMode    string
	SpeculateEnabled bool
	MaxBranches      int
	ReviewEnabled    bool
	ReviewLevel      string
}

// DefaultResolvedFeatures returns the zero-overhead default feature set with
// every new subsystem disabled.
func DefaultResolvedFeatures() ResolvedFeatures {
	return ResolvedFeatures{
		SemanticEnabled:  false,
		WorkspaceMode:    WorkspaceModeDirect,
		SpeculateEnabled: false,
		MaxBranches:      DefaultMaxSpeculateBranches,
		ReviewEnabled:    false,
		ReviewLevel:      ReviewLevelStandard,
	}
}

// IsEnabled reports whether semantic context tools are enabled.
func (c SemanticConfig) IsEnabled() bool {
	return c.Enabled != nil && *c.Enabled
}

// IsEnabled reports whether manual /speculate is enabled.
func (c SpeculateConfig) IsEnabled() bool {
	return c.Enabled != nil && *c.Enabled
}

// IsEnabled reports whether evidence collection and /review are enabled.
func (c ReviewConfig) IsEnabled() bool {
	return c.Enabled != nil && *c.Enabled
}

// ResolveFeatures normalizes and validates the [semantic], [workspace],
// [speculate], and [review] tables. Invalid enum values, out-of-range counts,
// or speculate.enabled=true without workspace.mode="worktree" return an error.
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

	f.SpeculateEnabled = c.Speculate.IsEnabled()
	// When workspace.mode is omitted, auto-promote to worktree for speculate so
	// users who only set speculate.enabled = true can still start pigo. An
	// explicit workspace.mode = "direct" remains a hard conflict error.
	if strings.TrimSpace(c.Workspace.Mode) == "" && f.SpeculateEnabled {
		f.WorkspaceMode = WorkspaceModeWorktree
	}
	if c.Speculate.MaxBranches != 0 {
		if c.Speculate.MaxBranches < 2 {
			return ResolvedFeatures{}, fmt.Errorf("invalid speculate.max_branches %d (must be >= 2)", c.Speculate.MaxBranches)
		}
		f.MaxBranches = c.Speculate.MaxBranches
	}

	f.ReviewEnabled = c.Review.IsEnabled()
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

// Validate enforces cross-feature dependency invariants and value bounds.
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
	if f.MaxBranches < 2 {
		return fmt.Errorf("invalid speculate.max_branches %d (must be >= 2)", f.MaxBranches)
	}
	if f.SpeculateEnabled && f.WorkspaceMode != WorkspaceModeWorktree {
		return fmt.Errorf("speculate.enabled=true requires workspace.mode=%q (got %q)", WorkspaceModeWorktree, f.WorkspaceMode)
	}
	return nil
}
