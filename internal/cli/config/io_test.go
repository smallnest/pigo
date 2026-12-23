package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpdateTheme_CreatesMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "config.toml")
	if err := UpdateTheme(path, "light"); err != nil {
		t.Fatalf("UpdateTheme: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(data) != "theme = \"light\"\n" {
		t.Fatalf("created config = %q", data)
	}
	cfg, err := LoadFileConfig(path)
	if err != nil {
		t.Fatalf("LoadFileConfig: %v", err)
	}
	if cfg.Theme != "light" {
		t.Fatalf("cfg.Theme = %q, want light", cfg.Theme)
	}
}

func TestUpdateTheme_ReplacesExistingKeyAndPreservesContent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	original := "# keep this comment\nmodel = \"m\"\ntheme = \"dark\"\n\n[connections.x]\nprovider = \"openai\"\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := UpdateTheme(path, "light"); err != nil {
		t.Fatalf("UpdateTheme: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	if !strings.Contains(got, "# keep this comment") {
		t.Errorf("comment was dropped:\n%s", got)
	}
	if strings.Contains(got, `theme = "dark"`) {
		t.Errorf("old theme value remained:\n%s", got)
	}
	if strings.Count(got, `theme = "light"`) != 1 {
		t.Errorf("want exactly one theme assignment:\n%s", got)
	}
	if !strings.Contains(got, "[connections.x]") || !strings.Contains(got, `provider = "openai"`) {
		t.Errorf("table content was altered:\n%s", got)
	}
	cfg, err := LoadFileConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Theme != "light" || cfg.Model != "m" {
		t.Fatalf("parsed cfg = %+v", cfg)
	}
}

func TestUpdateTheme_InsertsBeforeFirstTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	original := "model = \"m\"\n\n[memory]\nenabled = false\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := UpdateTheme(path, "dark"); err != nil {
		t.Fatalf("UpdateTheme: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	themePos := strings.Index(got, `theme = "dark"`)
	memoryPos := strings.Index(got, "[memory]")
	if themePos < 0 || memoryPos < 0 || themePos > memoryPos {
		t.Fatalf("theme must be inserted at top level before tables:\n%s", got)
	}
	cfg, err := LoadFileConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Theme != "dark" || cfg.Model != "m" {
		t.Fatalf("parsed cfg = %+v", cfg)
	}
}

func TestUpdateTheme_IgnoresNestedThemeKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	original := "[some]\ntheme = \"nested\"\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := UpdateTheme(path, "light"); err != nil {
		t.Fatalf("UpdateTheme: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	if !strings.Contains(got, "theme = \"nested\"") {
		t.Errorf("nested key should be untouched:\n%s", got)
	}
	if strings.Index(got, `theme = "light"`) > strings.Index(got, "[some]") {
		t.Errorf("new theme should be placed at top level:\n%s", got)
	}
}

func TestUpdateTheme_RejectsMalformedConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	original := "model = = =\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := UpdateTheme(path, "light"); err == nil {
		t.Fatal("UpdateTheme should reject malformed TOML")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != original {
		t.Fatalf("malformed config was modified: %q", data)
	}
}

func TestUpdateBool_TopLevelAndPreservesContent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	original := "# keep\nmodel = \"m\"\nno_tools = false\n\n[recap]\nenabled = true\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := UpdateBool(path, "no_tools", true); err != nil {
		t.Fatalf("UpdateBool: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	if !strings.Contains(got, "# keep") || !strings.Contains(got, "no_tools = true") || strings.Contains(got, "no_tools = false") {
		t.Errorf("top-level update wrong:\n%s", got)
	}
	cfg, err := LoadFileConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.NoTools || cfg.Model != "m" || !cfg.Recap.IsEnabled() {
		t.Errorf("parsed cfg = %+v", cfg)
	}
}

func TestUpdateBool_ReplacesNestedTableKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	original := "[recap]\nenabled = true # keep me\n\n[memory]\nenabled = true\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := UpdateBool(path, "recap.enabled", false); err != nil {
		t.Fatalf("UpdateBool: %v", err)
	}
	cfg, err := LoadFileConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Recap.IsEnabled() {
		t.Error("recap.enabled should now be false")
	}
	if got := cfg.Memory.Resolve().Enabled; !got {
		t.Error("memory.enabled should stay true")
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), "[memory]") {
		t.Errorf("unrelated table lost:\n%s", data)
	}
}

func TestUpdateBool_InsertsMissingKeyAndTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("model = \"m\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := UpdateBool(path, "memory.cc_index", true); err != nil {
		t.Fatalf("UpdateBool: %v", err)
	}
	cfg, err := LoadFileConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Memory.CCIndex {
		t.Error("memory.cc_index should be true")
	}

	// Insert another key into the now-existing table.
	if err := UpdateBool(path, "memory.reconcile_on_search", false); err != nil {
		t.Fatalf("UpdateBool second: %v", err)
	}
	cfg, err = LoadFileConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Memory.Resolve().ReconcileOnSearch {
		t.Error("memory.reconcile_on_search should be false")
	}
	if cfg.Memory.Resolve().Enabled != DefaultMemoryEnabled {
		t.Error("memory.enabled default should be unchanged")
	}
}

func TestUpdateBool_MissingFileCreates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := UpdateBool(path, "dream.enabled", false); err != nil {
		t.Fatalf("UpdateBool: %v", err)
	}
	data, _ := os.ReadFile(path)
	if string(data) != "[dream]\nenabled = false\n" {
		t.Errorf("created config = %q", data)
	}
	if err := UpdateBool(path, "bad key", true); err == nil {
		t.Error("invalid key should fail")
	}
}

func TestUpdateBool_RejectsMalformed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	original := "model = = =\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := UpdateBool(path, "no_tools", true); err == nil {
		t.Fatal("malformed config should be rejected")
	}
	data, _ := os.ReadFile(path)
	if string(data) != original {
		t.Error("malformed config was modified")
	}
}

func TestShowThinkingDefault(t *testing.T) {
	var cfg FileConfig
	if !cfg.IsShowThinking() {
		t.Error("absent show_thinking should default to true")
	}
	f := false
	cfg.ShowThinking = &f
	if cfg.IsShowThinking() {
		t.Error("explicit show_thinking=false should be false")
	}
}

func TestUpdateString_NestedTableAndPreservesContent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	original := "# keep me\nmodel = \"m\"\n\n[speculate]\nenabled = true\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := UpdateString(path, "workspace.mode", WorkspaceModeWorktree); err != nil {
		t.Fatalf("UpdateString: %v", err)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), "# keep me") || !strings.Contains(string(data), `mode = "worktree"`) {
		t.Fatalf("unexpected saved config:\n%s", data)
	}
	cfg, err := LoadFileConfig(path)
	if err != nil {
		t.Fatalf("LoadFileConfig: %v", err)
	}
	if cfg.Workspace.Mode != WorkspaceModeWorktree {
		t.Fatalf("Workspace.Mode = %q, want worktree", cfg.Workspace.Mode)
	}
}
