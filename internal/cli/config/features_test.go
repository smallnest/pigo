package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveFeaturesDefaults(t *testing.T) {
	var cfg FileConfig
	got, err := cfg.ResolveFeatures()
	if err != nil {
		t.Fatalf("ResolveFeatures: %v", err)
	}
	want := ResolvedFeatures{
		SemanticEnabled:  false,
		WorkspaceMode:    WorkspaceModeDirect,
		SpeculateEnabled: false,
		MaxBranches:      2,
		ReviewEnabled:    false,
		ReviewLevel:      ReviewLevelStandard,
	}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestResolveFeaturesValidOverrides(t *testing.T) {
	cfg := FileConfig{
		Semantic:  SemanticConfig{Enabled: boolPtr(true)},
		Workspace: WorkspaceConfig{Mode: "WORKTREE"},
		Speculate: SpeculateConfig{Enabled: boolPtr(true), MaxBranches: 3},
		Review:    ReviewConfig{Enabled: boolPtr(true), Level: "Thorough"},
	}
	got, err := cfg.ResolveFeatures()
	if err != nil {
		t.Fatalf("ResolveFeatures: %v", err)
	}
	if !got.SemanticEnabled || got.WorkspaceMode != "worktree" || !got.SpeculateEnabled || got.MaxBranches != 3 || !got.ReviewEnabled || got.ReviewLevel != "thorough" {
		t.Fatalf("unexpected resolved features: %+v", got)
	}
}

func TestResolveFeaturesValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		cfg  FileConfig
		want string
	}{
		{
			name: "speculate with explicit direct",
			cfg:  FileConfig{Workspace: WorkspaceConfig{Mode: WorkspaceModeDirect}, Speculate: SpeculateConfig{Enabled: boolPtr(true)}},
			want: "requires workspace.mode",
		},
		{
			name: "invalid workspace mode",
			cfg:  FileConfig{Workspace: WorkspaceConfig{Mode: "apfs_clone"}},
			want: "workspace.mode",
		},
		{
			name: "invalid review level",
			cfg:  FileConfig{Review: ReviewConfig{Level: "extreme"}},
			want: "review.level",
		},
		{
			name: "max_branches too low",
			cfg:  FileConfig{Speculate: SpeculateConfig{MaxBranches: 1}},
			want: "max_branches",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.cfg.ResolveFeatures()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestResolveFeaturesAutoPromotesWorktreeForSpeculateWhenUnset(t *testing.T) {
	cfg := FileConfig{Speculate: SpeculateConfig{Enabled: boolPtr(true)}}
	got, err := cfg.ResolveFeatures()
	if err != nil {
		t.Fatalf("expected omitted workspace.mode to auto-promote to worktree, got %v", err)
	}
	if got.WorkspaceMode != WorkspaceModeWorktree {
		t.Fatalf("WorkspaceMode = %q, want %q", got.WorkspaceMode, WorkspaceModeWorktree)
	}
}

func TestLoadFileConfigWithFeatureTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	content := `
[semantic]
enabled = true

[workspace]
mode = "worktree"

[speculate]
enabled = true
max_branches = 2

[review]
enabled = true
level = "minimal"
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFileConfig(path)
	if err != nil {
		t.Fatalf("LoadFileConfig: %v", err)
	}
	got, err := cfg.ResolveFeatures()
	if err != nil {
		t.Fatalf("ResolveFeatures: %v", err)
	}
	if !got.SemanticEnabled || got.WorkspaceMode != "worktree" || !got.SpeculateEnabled || !got.ReviewEnabled || got.ReviewLevel != "minimal" {
		t.Fatalf("unexpected features: %+v", got)
	}
}
