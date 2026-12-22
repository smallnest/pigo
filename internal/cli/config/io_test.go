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
