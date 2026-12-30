package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestFileConfigPath_XDGOverride(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/tmp/xdgroot")
	got := FileConfigPath()
	want := filepath.Join("/tmp/xdgroot", "pigo", "config.toml")
	if got != want {
		t.Fatalf("FileConfigPath() = %q, want %q", got, want)
	}
}

func TestFileConfigPath_DefaultHome(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "")
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	got := FileConfigPath()
	want := filepath.Join(home, ".config", "pigo", "config.toml")
	if got != want {
		t.Fatalf("FileConfigPath() = %q, want %q", got, want)
	}
}

func TestLoadFileConfig_Missing(t *testing.T) {
	cfg, err := LoadFileConfig(filepath.Join(t.TempDir(), "does-not-exist.toml"))
	if err != nil {
		t.Fatalf("missing file should not error, got %v", err)
	}
	if !reflect.DeepEqual(cfg, FileConfig{}) {
		t.Fatalf("missing file should yield zero config, got %+v", cfg)
	}
}

func TestLoadFileConfig_EmptyPath(t *testing.T) {
	cfg, err := LoadFileConfig("")
	if err != nil {
		t.Fatalf("empty path should not error, got %v", err)
	}
	if !reflect.DeepEqual(cfg, FileConfig{}) {
		t.Fatalf("empty path should yield zero config, got %+v", cfg)
	}
}

func TestLoadFileConfig_Valid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	content := `
model = "claude-opus-4-8"
base_url = "https://example.com"
api_key = "sk-test"
protocol = "anthropic"
provider = "deepseek"
thinking_level = "high"
output_format = "stream-json"
no_tools = true
no_skills = true
approve = true
system_prompt = "be terse"
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFileConfig(path)
	if err != nil {
		t.Fatalf("valid file should parse, got %v", err)
	}
	want := FileConfig{
		Model:         "claude-opus-4-8",
		BaseURL:       "https://example.com",
		APIKey:        "sk-test",
		Protocol:      "anthropic",
		Provider:      "deepseek",
		ThinkingLevel: "high",
		OutputFormat:  "stream-json",
		NoTools:       true,
		NoSkills:      true,
		Approve:       true,
		SystemPrompt:  "be terse",
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("parsed config = %+v, want %+v", cfg, want)
	}
}

func TestLoadFileConfig_ProviderProfiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	content := `
provider = "deepseek"

[providers.deepseek]
model = "deepseek-chat"
api_key_env = "DEEPSEEK_API_KEY"

[providers.company]
model = "internal-coder"
base_url = "https://llm.example.com/v1"
protocol = "openai"
api_key_env = "COMPANY_LLM_KEY"
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFileConfig(path)
	if err != nil {
		t.Fatalf("LoadFileConfig: %v", err)
	}
	if len(cfg.Providers) != 2 {
		t.Fatalf("Providers = %+v, want two profiles", cfg.Providers)
	}
	if got := cfg.Providers["deepseek"].Model; got != "deepseek-chat" {
		t.Errorf("deepseek model = %q, want deepseek-chat", got)
	}
	company := cfg.Providers["company"]
	if company.BaseURL != "https://llm.example.com/v1" || company.APIKeyEnv != "COMPANY_LLM_KEY" {
		t.Errorf("company profile = %+v", company)
	}
}

func TestLoadFileConfig_ConnectionsAndModels(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	content := `
connection = "deepseek-main"

[connections.deepseek-main]
provider = "deepseek"
model = "deepseek-chat"
api_key_env = "DEEPSEEK_API_KEY"

[connections.deepseek-main.models.deepseek-chat]
context_window = 128000
max_output_tokens = 8192
reasoning_effort = "high"
service_tier = "default"
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFileConfig(path)
	if err != nil {
		t.Fatalf("LoadFileConfig: %v", err)
	}
	connection := cfg.Connections["deepseek-main"]
	if connection.Provider != "deepseek" || connection.Model != "deepseek-chat" {
		t.Fatalf("connection = %+v", connection)
	}
	metadata, ok := cfg.ConnectionModel("deepseek-main", "deepseek-chat")
	if !ok {
		t.Fatal("expected connection model metadata")
	}
	if metadata.ContextWindow != 128000 || metadata.MaxOutputTokens != 8192 ||
		metadata.ReasoningEffort != "high" || metadata.ServiceTier != "default" {
		t.Fatalf("metadata = %+v", metadata)
	}
}

func TestConnectionProfilesCanonicalConnectionsOverrideLegacyProviders(t *testing.T) {
	cfg := FileConfig{
		Providers: map[string]ProviderProfile{
			"shared":      {Provider: "legacy", Model: "legacy-model"},
			"legacy-only": {Provider: "deepseek", Model: "deepseek-chat"},
		},
		Connections: map[string]ConnectionConfig{
			"shared":         {Provider: "openai-chat", Model: "canonical-model"},
			"canonical-only": {Provider: "anthropic", Model: "claude-model"},
		},
	}
	profiles := cfg.ConnectionProfiles()
	if got := profiles["shared"].Model; got != "canonical-model" {
		t.Errorf("canonical connection model = %q, want canonical-model", got)
	}
	if got := profiles["legacy-only"].Model; got != "deepseek-chat" {
		t.Errorf("legacy-only model = %q, want deepseek-chat", got)
	}
	if got := profiles["canonical-only"].Model; got != "claude-model" {
		t.Errorf("canonical-only model = %q, want claude-model", got)
	}
}

func TestLoadFileConfig_Malformed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.toml")
	if err := os.WriteFile(path, []byte("model = = ="), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFileConfig(path); err == nil {
		t.Fatal("malformed file should error")
	}
}

func TestLoadFileConfigPromptsArray(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	content := "prompts = [\"./my-prompts\", \"/abs/x.md\"]\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFileConfig(path)
	if err != nil {
		t.Fatalf("LoadFileConfig: %v", err)
	}
	if len(cfg.Prompts) != 2 || cfg.Prompts[0] != "./my-prompts" || cfg.Prompts[1] != "/abs/x.md" {
		t.Errorf("Prompts = %v, want [./my-prompts /abs/x.md]", cfg.Prompts)
	}
}

// TestGenericBaseURLEnvVar verifies the <PROVIDER>_BASE_URL name derivation,
// especially the hyphen→underscore conversion and uppercasing.
func TestGenericBaseURLEnvVar(t *testing.T) {
	cases := []struct {
		name string
		want string
	}{
		{"deepseek", "DEEPSEEK_BASE_URL"},
		{"zai-coding-cn", "ZAI_CODING_CN_BASE_URL"},
		{"vercel-ai-gateway", "VERCEL_AI_GATEWAY_BASE_URL"},
		{"", ""},
	}
	for _, c := range cases {
		if got := GenericBaseURLEnvVar(c.name); got != c.want {
			t.Errorf("GenericBaseURLEnvVar(%q) = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestLoadFileConfig_DreamTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	content := `
[dream]
enabled = false
interval_days = 14
recent_sessions = 50
model = "fast"
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFileConfig(path)
	if err != nil {
		t.Fatalf("LoadFileConfig: %v", err)
	}
	if cfg.Dream.Enabled == nil || *cfg.Dream.Enabled {
		t.Errorf("Dream.Enabled = %v, want explicit false", cfg.Dream.Enabled)
	}
	if cfg.Dream.IntervalDays != 14 {
		t.Errorf("Dream.IntervalDays = %d, want 14", cfg.Dream.IntervalDays)
	}
	if cfg.Dream.RecentSessions != 50 {
		t.Errorf("Dream.RecentSessions = %d, want 50", cfg.Dream.RecentSessions)
	}
	if cfg.Dream.Model != "fast" {
		t.Errorf("Dream.Model = %q, want %q", cfg.Dream.Model, "fast")
	}
}

func TestLoadFileConfig_DreamTableAbsent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("model = \"foo\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFileConfig(path)
	if err != nil {
		t.Fatalf("LoadFileConfig: %v", err)
	}
	// Absent [dream] table: Enabled pointer nil (→ default true downstream),
	// ints zero (→ defaults downstream). Parsing must not error.
	if cfg.Dream.Enabled != nil || cfg.Dream.IntervalDays != 0 || cfg.Dream.RecentSessions != 0 || cfg.Dream.Model != "" {
		t.Errorf("absent dream table = %+v, want zero-value", cfg.Dream)
	}
}

func TestLoadFileConfig_RecapTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[recap]\nenabled = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFileConfig(path)
	if err != nil {
		t.Fatalf("LoadFileConfig: %v", err)
	}
	if cfg.Recap.IsEnabled() {
		t.Fatal("explicit enabled = false should disable auto recap")
	}
	if (RecapConfig{}).IsEnabled() != true {
		t.Fatal("absent enabled should default to true")
	}
	enabled := true
	if !(RecapConfig{Enabled: &enabled}).IsEnabled() {
		t.Fatal("explicit enabled = true should enable auto recap")
	}
	// idle_seconds is optional plumbing here; IdleDelay owns the 60s default.
	if got := (RecapConfig{}).IdleDelay(); got != DefaultRecapIdleSeconds*time.Second {
		t.Fatalf("absent idle_seconds = %v, want %ds", got, DefaultRecapIdleSeconds)
	}
	zero, negative := 0, -5
	for _, v := range []*int{&zero, &negative} {
		if got := (RecapConfig{IdleSeconds: v}).IdleDelay(); got != DefaultRecapIdleSeconds*time.Second {
			t.Fatalf("non-positive idle_seconds = %v, want default", got)
		}
	}
	if got := cfg.Recap.IdleDelay(); got != DefaultRecapIdleSeconds*time.Second {
		t.Fatalf("absent idle_seconds in file = %v, want default", got)
	}
}

func TestLoadFileConfig_RecapIdleSeconds(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("[recap]\nidle_seconds = 45\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFileConfig(path)
	if err != nil {
		t.Fatalf("LoadFileConfig: %v", err)
	}
	if got := cfg.Recap.IdleDelay(); got != 45*time.Second {
		t.Fatalf("[recap] idle_seconds = 45 resolved to %v, want 45s", got)
	}
	if !cfg.Recap.IsEnabled() {
		t.Fatal("idle_seconds alone must leave auto recap enabled")
	}
}

func TestLoadFileConfig_StatusLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	content := `
[status_line]
type = "command"
command = "~/.local/bin/pigo-statusline"
refresh_ms = 500
timeout_ms = 1500
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFileConfig(path)
	if err != nil {
		t.Fatalf("LoadFileConfig: %v", err)
	}
	sl := cfg.StatusLine
	if !sl.Enabled() || sl.EffectiveCommand() != "~/.local/bin/pigo-statusline" {
		t.Fatalf("status line config = %+v", sl)
	}
	if sl.RefreshInterval() != 500*time.Millisecond || sl.Timeout() != 1500*time.Millisecond {
		t.Fatalf("intervals = %v / %v", sl.RefreshInterval(), sl.Timeout())
	}
}

func TestStatusLineConfigDefaultsAndDisable(t *testing.T) {
	sl := StatusLineConfig{Command: "echo hi"}
	if !sl.Enabled() || sl.EffectiveCommand() != "echo hi" {
		t.Fatalf("default type should be command: %+v", sl)
	}
	if sl.RefreshInterval() != 2*time.Second || sl.Timeout() != 5*time.Second {
		t.Fatalf("defaults = %v / %v", sl.RefreshInterval(), sl.Timeout())
	}
	if (StatusLineConfig{}).Enabled() {
		t.Fatal("empty status line config should be disabled")
	}
	if (StatusLineConfig{Type: "http", Command: "echo hi"}).Enabled() {
		t.Fatal("unsupported status line type should be disabled")
	}
}

func TestShowToolCallsDefault(t *testing.T) {
	var cfg FileConfig
	if !cfg.IsShowToolCalls() {
		t.Error("absent show_tool_calls should default to true")
	}
	f := false
	cfg.ShowToolCalls = &f
	if cfg.IsShowToolCalls() {
		t.Error("explicit show_tool_calls=false should be false")
	}
}

func TestPredictPromptDefaultAndExplicit(t *testing.T) {
	var cfg FileConfig
	if cfg.IsPredictPrompt() {
		t.Error("absent predict_prompt should default to false")
	}
	enabled := true
	cfg.PredictPrompt = &enabled
	if !cfg.IsPredictPrompt() {
		t.Error("explicit predict_prompt=true should be true")
	}
}
