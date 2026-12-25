package prompts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/cli"
	"github.com/smallnest/pigo/internal/cli/config"
	"github.com/smallnest/pigo/internal/runtime"
)

// TestThinkCommandSwitchesLevel verifies /think mutates the live thinking level
// so the next turn picks it up, and that a bare /think reports the current level.
func TestThinkCommandSwitchesLevel(t *testing.T) {
	live := &cli.LiveConfig{Model: "test", ProviderName: "test", ThinkingLevel: agentcore.ThinkingMedium}
	reg := runtime.NewSlashRegistry()
	RegisterLiveCommands(reg, live, nil)

	out, err := reg.ResolveOutcome("/think high")
	if err != nil {
		t.Fatalf("ResolveOutcome /think high: %v", err)
	}
	if live.ThinkingLevel != agentcore.ThinkingHigh {
		t.Errorf("ThinkingLevel = %q, want high", live.ThinkingLevel)
	}
	if !strings.Contains(out.Message, "high") {
		t.Errorf("message = %q, want it to mention high", out.Message)
	}

	// Bare /think reports the current level without changing it.
	out, err = reg.ResolveOutcome("/think")
	if err != nil {
		t.Fatalf("ResolveOutcome /think: %v", err)
	}
	if live.ThinkingLevel != agentcore.ThinkingHigh {
		t.Errorf("bare /think mutated level to %q", live.ThinkingLevel)
	}
	if !strings.Contains(out.Message, "high") {
		t.Errorf("bare /think message = %q, want current level high", out.Message)
	}
}

// TestThinkCommandRejectsInvalid verifies an unknown level is rejected and the
// live level is left unchanged.
func TestThinkCommandRejectsInvalid(t *testing.T) {
	live := &cli.LiveConfig{Model: "test", ProviderName: "test", ThinkingLevel: agentcore.ThinkingLow}
	reg := runtime.NewSlashRegistry()
	RegisterLiveCommands(reg, live, nil)

	out, err := reg.ResolveOutcome("/think bogus")
	if err != nil {
		t.Fatalf("ResolveOutcome /think bogus: %v", err)
	}
	if live.ThinkingLevel != agentcore.ThinkingLow {
		t.Errorf("invalid level changed ThinkingLevel to %q", live.ThinkingLevel)
	}
	if !strings.Contains(out.Message, "invalid") {
		t.Errorf("message = %q, want an invalid-level notice", out.Message)
	}
}

// TestEffortAliasesThink verifies /effort behaves identically to /think: it
// switches the live thinking level and a bare /effort reports the current level.
func TestEffortAliasesThink(t *testing.T) {
	live := &cli.LiveConfig{Model: "test", ProviderName: "test", ThinkingLevel: agentcore.ThinkingMedium}
	reg := runtime.NewSlashRegistry()
	RegisterLiveCommands(reg, live, nil)

	out, err := reg.ResolveOutcome("/effort high")
	if err != nil {
		t.Fatalf("ResolveOutcome /effort high: %v", err)
	}
	if live.ThinkingLevel != agentcore.ThinkingHigh {
		t.Errorf("ThinkingLevel = %q, want high", live.ThinkingLevel)
	}
	if !strings.Contains(out.Message, "high") {
		t.Errorf("message = %q, want it to mention high", out.Message)
	}

	out, err = reg.ResolveOutcome("/effort")
	if err != nil {
		t.Fatalf("ResolveOutcome /effort: %v", err)
	}
	if !strings.Contains(out.Message, "high") {
		t.Errorf("bare /effort message = %q, want current level high", out.Message)
	}
}

// TestEffortPersistsThinkingLevel verifies /effort writes the chosen level to
// config.toml's top-level thinking_level so the next launch keeps it, without
// disturbing other keys.
func TestEffortPersistsThinkingLevel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	seed := "# user config\nmodel = \"gpt-5\"\n\n[recap]\nenabled = false\n"
	if err := os.WriteFile(path, []byte(seed), 0o600); err != nil {
		t.Fatalf("seed config: %v", err)
	}

	live := &cli.LiveConfig{Model: "test", ProviderName: "test", ConfigPath: path}
	reg := runtime.NewSlashRegistry()
	RegisterLiveCommands(reg, live, nil)

	out, err := reg.ResolveOutcome("/effort high")
	if err != nil {
		t.Fatalf("ResolveOutcome /effort high: %v", err)
	}
	if !strings.Contains(out.Message, "saved to "+path) {
		t.Errorf("message = %q, want a saved-to notice", out.Message)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	content := string(data)
	if !strings.Contains(content, "thinking_level = \"high\"") {
		t.Errorf("config = %q, want thinking_level = \"high\"", content)
	}
	for _, keep := range []string{`model = "gpt-5"`, "[recap]", "enabled = false"} {
		if !strings.Contains(content, keep) {
			t.Errorf("config lost %q:\n%s", keep, content)
		}
	}
	cfg, err := config.LoadFileConfig(path)
	if err != nil {
		t.Fatalf("LoadFileConfig: %v", err)
	}
	if cfg.ThinkingLevel != "high" {
		t.Errorf("ThinkingLevel = %q, want high", cfg.ThinkingLevel)
	}
}

// TestThinkInvalidLevelDoesNotPersist verifies a rejected level leaves the
// config file untouched.
func TestThinkInvalidLevelDoesNotPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	live := &cli.LiveConfig{Model: "test", ProviderName: "test", ConfigPath: path}
	reg := runtime.NewSlashRegistry()
	RegisterLiveCommands(reg, live, nil)

	if _, err := reg.ResolveOutcome("/think bogus"); err != nil {
		t.Fatalf("ResolveOutcome /think bogus: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("invalid level wrote config file (stat err = %v)", err)
	}
}
