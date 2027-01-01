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
		SemanticEnabled: false,
		WorkspaceMode:   WorkspaceModeDirect,
		ReviewEnabled:   false,
		ReviewLevel:     ReviewLevelStandard,
	}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestResolveFeaturesValidOverrides(t *testing.T) {
	cfg := FileConfig{
		Semantic:  SemanticConfig{Enabled: boolPtr(true)},
		Workspace: WorkspaceConfig{Mode: "WORKTREE"},
		Review:    ReviewConfig{Enabled: boolPtr(true), Level: "Thorough", Adaptive: true, Learn: true},
	}
	got, err := cfg.ResolveFeatures()
	if err != nil {
		t.Fatalf("ResolveFeatures: %v", err)
	}
	if !got.SemanticEnabled || got.WorkspaceMode != "worktree" || !got.ReviewEnabled || got.ReviewLevel != "thorough" || !got.ReviewAdaptive || !got.ReviewLearn {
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
			name: "invalid workspace mode",
			cfg:  FileConfig{Workspace: WorkspaceConfig{Mode: "apfs_clone"}},
			want: "workspace.mode",
		},
		{
			name: "invalid review level",
			cfg:  FileConfig{Review: ReviewConfig{Level: "extreme"}},
			want: "review.level",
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

func TestLoadFileConfigWithFeatureTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	content := `
[semantic]
enabled = true

[workspace]
mode = "worktree"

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
	if !got.SemanticEnabled || got.WorkspaceMode != "worktree" || !got.ReviewEnabled || got.ReviewLevel != "minimal" {
		t.Fatalf("unexpected features: %+v", got)
	}
}
