package main

// Tests for the thin CLI entry point: the dispatch seam (options+writers →
// exit code), the config.toml overlay (applyFileConfig precedence), and the
// settings-tier prompts pass-through. These exercise the branching without
// spawning a provider or re-parsing the global flag set.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	flag "github.com/spf13/pflag"

	"github.com/smallnest/pigo/internal/cli/config"
	"github.com/smallnest/pigo/internal/cli/run"
	"github.com/smallnest/pigo/internal/provider"
	"github.com/smallnest/pigo/internal/session"
)

// --- dispatch seam ---

// TestDispatchListSessionsEmpty verifies --list-sessions is a standalone action
// that succeeds (exit 0) and prints the empty-store message, using an isolated
// PIGO_HOME so it never touches the real session store.
func TestDispatchListSessionsEmpty(t *testing.T) {
	t.Setenv("PIGO_HOME", t.TempDir())
	var out, errOut bytes.Buffer
	code := dispatch(context.Background(), cliOptions{listSessions: true}, &out, &errOut)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (errOut=%q)", code, errOut.String())
	}
	if !strings.Contains(out.String(), "no sessions") {
		t.Errorf("out = %q, want the empty-store message", out.String())
	}
}

// TestDispatchContinueNoSessions verifies --continue with an empty store is an
// error (exit 1) that says there is nothing to continue, rather than starting a
// blank REPL.
func TestDispatchContinueNoSessions(t *testing.T) {
	t.Setenv("PIGO_HOME", t.TempDir())
	// Ensure a non-terminal path is not taken before the continue guard: continue
	// resolves the id first and errors when the store is empty.
	var out, errOut bytes.Buffer
	code := dispatch(context.Background(), cliOptions{continueLast: true}, &out, &errOut)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (errOut=%q)", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), "no sessions to continue") {
		t.Errorf("errOut = %q, want the no-sessions-to-continue message", errOut.String())
	}
}

// TestDispatchNoPromptNonTerminal verifies the CI/pipe guard: no prompt, no
// resume, and a non-terminal stdout is a usage error (exit 2) with a diagnostic
// on errOut — reachable now that dispatch takes its writers as parameters.
func TestDispatchNoPromptNonTerminal(t *testing.T) {
	var out, errOut bytes.Buffer
	code := dispatch(context.Background(), cliOptions{}, &out, &errOut)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if !strings.Contains(errOut.String(), "no prompt") {
		t.Errorf("errOut = %q, want it to mention the missing prompt", errOut.String())
	}
}

// TestDispatchBadOutputFormat verifies an unknown --output-format is rejected
// (exit 2) before any provider work, naming the offending value.
func TestDispatchBadOutputFormat(t *testing.T) {
	var out, errOut bytes.Buffer
	code := dispatch(context.Background(), cliOptions{prompt: "hi", outputFmt: "yaml"}, &out, &errOut)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if !strings.Contains(errOut.String(), "yaml") {
		t.Errorf("errOut = %q, want it to name the bad format", errOut.String())
	}
}

func TestDispatchForkSessionRequiresResumeTarget(t *testing.T) {
	var out, errOut bytes.Buffer
	code := dispatch(context.Background(), cliOptions{forkSession: true, prompt: "hi"}, &out, &errOut)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	if !strings.Contains(errOut.String(), "--fork-session requires --resume or --continue") {
		t.Errorf("errOut = %q", errOut.String())
	}
}

func TestDispatchResumeUnknownSessionFailsCleanly(t *testing.T) {
	t.Setenv("PIGO_HOME", t.TempDir())
	var out, errOut bytes.Buffer
	code := dispatch(context.Background(), cliOptions{resumeID: "does-not-exist", prompt: "hi"}, &out, &errOut)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (errOut=%q)", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), "cannot resume") {
		t.Errorf("errOut = %q, want a resume diagnostic", errOut.String())
	}
}

// TestDispatchSessionIDValidation covers --session-id's usage errors before
// any provider or session work: bad id, conflict with resume, and an existing id.
func TestDispatchSessionIDValidation(t *testing.T) {
	t.Setenv("PIGO_HOME", t.TempDir())
	var out, errOut bytes.Buffer
	code := dispatch(context.Background(), cliOptions{prompt: "hi", sessionID: "../escape"}, &out, &errOut)
	if code != 2 || !strings.Contains(errOut.String(), "--session-id") {
		t.Fatalf("bad id: code=%d errOut=%q", code, errOut.String())
	}
	errOut.Reset()
	code = dispatch(context.Background(), cliOptions{prompt: "hi", sessionID: "s1", resumeID: "s2"}, &out, &errOut)
	if code != 2 || !strings.Contains(errOut.String(), "cannot be combined") {
		t.Fatalf("conflict: code=%d errOut=%q", code, errOut.String())
	}
	store, err := session.NewStore(filepath.Join(os.Getenv("PIGO_HOME"), "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(session.SessionHeader{ID: "taken"}, nil); err != nil {
		t.Fatal(err)
	}
	errOut.Reset()
	code = dispatch(context.Background(), cliOptions{prompt: "hi", sessionID: "taken"}, &out, &errOut)
	if code != 2 || !strings.Contains(errOut.String(), "already exists") {
		t.Fatalf("existing: code=%d errOut=%q", code, errOut.String())
	}
}

func TestDispatchListSessionsShowsNameAndModel(t *testing.T) {
	t.Setenv("PIGO_HOME", t.TempDir())
	store, err := session.NewStore(filepath.Join(os.Getenv("PIGO_HOME"), "sessions"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	h := session.SessionHeader{
		ID: "s1", Name: "auth-refactor", Model: "claude-sonnet", Provider: "anthropic",
		CreatedAt: now, UpdatedAt: now,
	}
	if err := store.Save(h, nil); err != nil {
		t.Fatalf("Save: %v", err)
	}
	var out, errOut bytes.Buffer
	code := dispatch(context.Background(), cliOptions{listSessions: true}, &out, &errOut)
	if code != 0 {
		t.Fatalf("exit code = %d, errOut=%q", code, errOut.String())
	}
	for _, want := range []string{"auth-refactor (s1)", "claude-sonnet (anthropic)"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("listing missing %q:\n%s", want, out.String())
		}
	}
}

func TestPreprocessResumeArgs(t *testing.T) {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	var resume, prompt, model string
	var approve bool
	fs.StringVarP(&resume, "resume", "r", "", "")
	fs.StringVarP(&prompt, "print", "p", "", "")
	fs.StringVarP(&model, "model", "m", "", "")
	fs.BoolVarP(&approve, "approve", "a", false, "")

	sentinel := "--resume=" + resumePickerSentinel
	tests := []struct {
		name string
		args []string
		want []string
	}{
		{name: "bare resume at end", args: []string{"--resume"}, want: []string{sentinel}},
		{name: "bare shorthand at end", args: []string{"-r"}, want: []string{sentinel}},
		{name: "resume before flag", args: []string{"--resume", "--approve"}, want: []string{sentinel, "--approve"}},
		{name: "resume with value", args: []string{"--resume", "auth"}, want: []string{"--resume", "auth"}},
		{name: "resume equals value", args: []string{"--resume=auth"}, want: []string{"--resume=auth"}},
		{name: "shorthand with value", args: []string{"-r", "auth"}, want: []string{"-r", "auth"}},
		{name: "resume as prompt value", args: []string{"-p", "--resume"}, want: []string{"-p", "--resume"}},
		{name: "resume as long flag value", args: []string{"--print", "--resume"}, want: []string{"--print", "--resume"}},
		{name: "double dash stops scanning", args: []string{"--", "--resume"}, want: []string{"--", "--resume"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := preprocessResumeArgs(fs, tt.args)
			if strings.Join(got, "\x1f") != strings.Join(tt.want, "\x1f") {
				t.Errorf("preprocessResumeArgs(%v) = %v, want %v", tt.args, got, tt.want)
			}
		})
	}
}

func TestApplyResumedSessionConfigPrecedence(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	// CLI --model wins; session values fill the unset fields over defaults.
	opts := cliOptions{
		model:    "cli-model",
		explicit: map[string]bool{"model": true},
	}
	h := session.SessionHeader{
		Model:         "session-model",
		Provider:      "anthropic",
		Connection:    "work",
		BaseURL:       "https://session.example",
		ThinkingLevel: "high",
	}
	applyResumedSessionConfig(&opts, h)
	if opts.model != "cli-model" {
		t.Errorf("model = %q, want explicit CLI model to win", opts.model)
	}
	if opts.provider != "anthropic" || opts.baseURL != "https://session.example" ||
		opts.thinkingLevel != "high" || opts.connection != "work" {
		t.Errorf("session fields not restored: %+v", opts)
	}
}

func TestApplyResumedSessionConfigCustomProtocolBeatsProviderName(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	opts := cliOptions{model: "openrouter/free", provider: "openrouter"}
	h := session.SessionHeader{
		Model:    "gpt-5",
		Provider: "openai",
		BaseURL:  "https://custom.example/v1",
		Protocol: "openai/resp_api",
	}
	applyResumedSessionConfig(&opts, h)
	if opts.provider != "" {
		t.Errorf("provider = %q, want empty so the protocol branch resolves the custom endpoint", opts.provider)
	}
	if opts.protocol != "openai/resp_api" || opts.baseURL != "https://custom.example/v1" {
		t.Errorf("custom endpoint not restored: %+v", opts)
	}
}

func TestApplyResumedSessionConfigReappliesConnectionProfile(t *testing.T) {
	cfgHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	dir := filepath.Join(cfgHome, "pigo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := `[connections.work]
provider = "deepseek"
model = "deepseek-chat"
base_url = "https://work.example/v1"
protocol = "openai/resp_api"
api_key = "sk-work"
`
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	opts := cliOptions{model: "openrouter/free", explicit: map[string]bool{}}
	h := session.SessionHeader{
		Model:      "deepseek-chat",
		Provider:   "deepseek",
		Connection: "work",
	}
	applyResumedSessionConfig(&opts, h)
	if opts.connection != "work" || opts.apiKey != "sk-work" || opts.baseURL != "https://work.example/v1" ||
		opts.protocol != "openai/resp_api" || opts.provider != "deepseek" {
		t.Errorf("connection profile not restored: %+v", opts)
	}
}

// TestDispatchTUIGating verifies the pure entry-gating predicate shouldUseTUI
// (US-001, SPEC 4.2/5.2) that dispatch uses to choose the full-screen TUI vs the
// line-based REPL on the no-prompt path. The decision is tested directly so it
// needs no real TTY and never spawns Bubble Tea: TUI only when stdout is a TTY
// and --no-tui is unset; --no-tui or a non-terminal stdout always forces REPL.
func TestDispatchTUIGating(t *testing.T) {
	tests := []struct {
		name  string
		opts  cliOptions
		isTTY bool
		want  bool
	}{
		{name: "TTY and no flag uses TUI", opts: cliOptions{}, isTTY: true, want: true},
		{name: "--no-tui forces REPL on a TTY", opts: cliOptions{noTUI: true}, isTTY: true, want: false},
		{name: "non-TTY never uses TUI", opts: cliOptions{}, isTTY: false, want: false},
		{name: "non-TTY with --no-tui stays REPL", opts: cliOptions{noTUI: true}, isTTY: false, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldUseTUI(tt.opts, tt.isTTY); got != tt.want {
				t.Errorf("shouldUseTUI(%+v, %v) = %v, want %v", tt.opts, tt.isTTY, got, tt.want)
			}
		})
	}
}

// TestCwdChdirRootsEnv verifies the guarantee --cwd relies on: after the
// process working directory is switched (what the --cwd flag does via os.Chdir),
// run.SetupEnv roots the run — and thus the built-in file tools — at that
// directory. This is the contract that lets pigo be pointed at an arbitrary
// project root as an SDK backend. It exercises the downstream effect rather than
// re-parsing flags, since the chdir itself lives in main().
func TestCwdChdirRootsEnv(t *testing.T) {
	orig, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(orig) })

	dir := t.TempDir()
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Chdir: %v", err)
	}
	// macOS temp dirs are symlinks (/tmp → /private/tmp); os.Getwd resolves them,
	// so compare against the resolved form.
	want, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}

	env, err := run.SetupEnv("openrouter/free", "", "", "", "", true /*noTools*/, true /*noSkills*/, "", nil, false /*memEnabled*/, run.ToolPolicy{}, "")
	if err != nil {
		t.Fatalf("SetupEnv: %v", err)
	}
	if env.Cwd != want {
		t.Errorf("env.Cwd = %q, want %q (the chdir'd directory)", env.Cwd, want)
	}
}

// TestUpdateIsSelfUpdate verifies the US-003 `pigo update` routing classifier:
// no positional package name (including flags-only invocations like
// `pigo update --check`) routes to binary self-update (true); any positional
// package name routes to pkgmgr package-update (false). Tested directly so the
// dispatch split needs no argv parsing or spawning either update path.
func TestUpdateIsSelfUpdate(t *testing.T) {
	tests := []struct {
		name string
		rest []string
		want bool
	}{
		{name: "no args is self-update", rest: nil, want: true},
		{name: "empty slice is self-update", rest: []string{}, want: true},
		{name: "flags-only is self-update", rest: []string{"--check"}, want: true},
		{name: "multiple flags is self-update", rest: []string{"--check", "-v"}, want: true},
		{name: "single package name is package-update", rest: []string{"pi-mcp-adapter"}, want: false},
		{name: "multiple package names is package-update", rest: []string{"a", "b"}, want: false},
		{name: "flag then package name is package-update", rest: []string{"--check", "pkg"}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := updateIsSelfUpdate(tt.rest); got != tt.want {
				t.Errorf("updateIsSelfUpdate(%v) = %v, want %v", tt.rest, got, tt.want)
			}
		})
	}
}

// --- config.toml overlay ---

// changedSet turns a set of flag names into a lookup func for applyFileConfig.
func changedSet(names ...string) func(string) bool {
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	return func(name string) bool { return set[name] }
}

func TestApplyFileConfig_FillsUnsetFlags(t *testing.T) {
	opts := cliOptions{model: "openrouter/free", outputFmt: "text"}
	cfg := config.FileConfig{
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
	applyFileConfig(&opts, cfg, changedSet())

	if opts.model != "claude-opus-4-8" {
		t.Errorf("model = %q, want claude-opus-4-8", opts.model)
	}
	if opts.baseURL != "https://example.com" {
		t.Errorf("baseURL = %q", opts.baseURL)
	}
	if opts.apiKey != "sk-test" {
		t.Errorf("apiKey = %q", opts.apiKey)
	}
	if opts.protocol != "anthropic" {
		t.Errorf("protocol = %q", opts.protocol)
	}
	if opts.provider != "deepseek" {
		t.Errorf("provider = %q", opts.provider)
	}
	if opts.thinkingLevel != "high" {
		t.Errorf("thinkingLevel = %q", opts.thinkingLevel)
	}
	if opts.outputFmt != "stream-json" {
		t.Errorf("outputFmt = %q", opts.outputFmt)
	}
	if !opts.noTools || !opts.noSkills || !opts.approve {
		t.Errorf("bool flags not applied: %+v", opts)
	}
	if opts.systemPrompt != "be terse" {
		t.Errorf("systemPrompt = %q", opts.systemPrompt)
	}
}

func TestApplyFileConfig_CLIWins(t *testing.T) {
	opts := cliOptions{model: "cli-model", outputFmt: "text"}
	cfg := config.FileConfig{Model: "config-model", OutputFormat: "stream-json"}
	// --model was set on the command line; --output-format was not.
	applyFileConfig(&opts, cfg, changedSet("model"))

	if opts.model != "cli-model" {
		t.Errorf("CLI model should win, got %q", opts.model)
	}
	if opts.outputFmt != "stream-json" {
		t.Errorf("unset output-format should take config value, got %q", opts.outputFmt)
	}
}

func TestApplyFileConfig_EmptyConfigNoChange(t *testing.T) {
	opts := cliOptions{model: "openrouter/free", outputFmt: "text"}
	applyFileConfig(&opts, config.FileConfig{}, changedSet())
	if opts.model != "openrouter/free" || opts.outputFmt != "text" {
		t.Fatalf("empty config should not change opts, got %+v", opts)
	}
	if opts.baseURL != "" || opts.provider != "" || opts.noTools {
		t.Fatalf("empty config should leave unset fields empty, got %+v", opts)
	}
	if !opts.autoRecap {
		t.Fatal("auto recap should default to enabled")
	}
}

func TestApplyFileConfig_RecapDisabled(t *testing.T) {
	opts := cliOptions{}
	disabled := false
	applyFileConfig(&opts, config.FileConfig{Recap: config.RecapConfig{Enabled: &disabled}}, changedSet())
	if opts.autoRecap {
		t.Fatal("[recap] enabled = false should disable auto recap")
	}
}

func TestApplyFileConfig_RecapIdleSeconds(t *testing.T) {
	opts := cliOptions{}
	applyFileConfig(&opts, config.FileConfig{}, changedSet())
	if want := config.DefaultRecapIdleSeconds * time.Second; opts.autoRecapIdle != want {
		t.Fatalf("absent [recap] idle = %v, want %v", opts.autoRecapIdle, want)
	}
	secs := 45
	applyFileConfig(&opts, config.FileConfig{Recap: config.RecapConfig{IdleSeconds: &secs}}, changedSet())
	if opts.autoRecapIdle != 45*time.Second {
		t.Fatalf("[recap] idle_seconds = 45 resolved to %v, want 45s", opts.autoRecapIdle)
	}
	if !opts.autoRecap {
		t.Fatal("idle_seconds alone must leave auto recap enabled")
	}
}

func TestApplyFileConfig_BuiltInProviderProfile(t *testing.T) {
	opts := cliOptions{model: "openrouter/free"}
	cfg := config.FileConfig{
		Provider: "deepseek",
		Providers: map[string]config.ProviderProfile{
			"deepseek": {
				Model:     "deepseek-chat",
				APIKeyEnv: "DEEPSEEK_API_KEY",
			},
		},
	}
	t.Setenv("DEEPSEEK_API_KEY", "sk-from-env")
	applyFileConfig(&opts, cfg, changedSet())
	if opts.provider != "deepseek" || opts.model != "deepseek-chat" {
		t.Errorf("profile selection = provider %q, model %q", opts.provider, opts.model)
	}
	if opts.apiKey != "sk-from-env" {
		t.Errorf("api key = %q, want profile env value", opts.apiKey)
	}
}

func TestApplyFileConfig_CustomProviderProfile(t *testing.T) {
	opts := cliOptions{provider: "company", model: "openrouter/free"}
	cfg := config.FileConfig{
		Providers: map[string]config.ProviderProfile{
			"company": {
				Model:     "internal-coder",
				BaseURL:   "https://llm.example.com/v1",
				Protocol:  "anthropic",
				APIKeyEnv: "COMPANY_LLM_KEY",
			},
		},
	}
	t.Setenv("COMPANY_LLM_KEY", "sk-company")
	applyFileConfig(&opts, cfg, changedSet("provider"))
	if opts.provider != "" {
		t.Errorf("provider = %q, want empty registry provider for custom profile", opts.provider)
	}
	if opts.model != "internal-coder" || opts.baseURL != "https://llm.example.com/v1" || opts.protocol != "anthropic" {
		t.Errorf("custom profile = provider %q, model %q, base URL %q, protocol %q", opts.provider, opts.model, opts.baseURL, opts.protocol)
	}
	if opts.apiKey != "sk-company" {
		t.Errorf("api key = %q, want profile env value", opts.apiKey)
	}
	if _, resolvedName, err := provider.ResolveProvider(opts.model, opts.baseURL, opts.protocol, opts.provider, func(string) string {
		return opts.apiKey
	}); err != nil {
		t.Fatalf("custom profile should resolve: %v", err)
	} else if resolvedName != "anthropic" {
		t.Errorf("resolved provider = %q, want anthropic transport", resolvedName)
	}
}

func TestApplyFileConfig_ProfileCLIWins(t *testing.T) {
	opts := cliOptions{provider: "deepseek", model: "cli-model", baseURL: "https://cli.example/v1", apiKey: "cli-key"}
	cfg := config.FileConfig{
		Provider: "deepseek",
		Providers: map[string]config.ProviderProfile{
			"deepseek": {
				Model:   "profile-model",
				BaseURL: "https://profile.example/v1",
				APIKey:  "profile-key",
			},
		},
	}
	applyFileConfig(&opts, cfg, changedSet("provider", "model", "base-url", "api-key"))
	if opts.provider != "deepseek" || opts.model != "cli-model" || opts.baseURL != "https://cli.example/v1" || opts.apiKey != "cli-key" {
		t.Errorf("CLI precedence lost: %+v", opts)
	}
}

func TestApplyFileConfig_ConnectionProfileAndModelMetadata(t *testing.T) {
	opts := cliOptions{model: "openrouter/free"}
	cfg := config.FileConfig{
		Connection: "company-gateway",
		Connections: map[string]config.ConnectionConfig{
			"company-gateway": {
				Provider: "openai-chat",
				Model:    "internal-coder",
				BaseURL:  "https://llm.example.com/v1",
				Protocol: "openai",
				APIKey:   "profile-key",
				Models: map[string]config.ModelConfig{
					"internal-coder": {
						ContextWindow:   128000,
						MaxOutputTokens: 16384,
						ReasoningEffort: "high",
						ServiceTier:     "default",
					},
				},
			},
		},
	}
	applyFileConfig(&opts, cfg, changedSet())
	if opts.connection != "company-gateway" || opts.provider != "" {
		t.Fatalf("connection selection = connection %q, provider %q", opts.connection, opts.provider)
	}
	if opts.model != "internal-coder" || opts.baseURL != "https://llm.example.com/v1" || opts.protocol != "openai" {
		t.Fatalf("connection transport = %+v", opts)
	}
	if opts.apiKey != "profile-key" || opts.contextWindow != 128000 || opts.maxOutputTokens != 16384 ||
		opts.thinkingLevel != "high" || opts.serviceTier != "default" {
		t.Fatalf("connection metadata = %+v", opts)
	}
}

func TestApplyFileConfig_ConnectionCLIFlagsWin(t *testing.T) {
	opts := cliOptions{
		connection:    "cli-connection",
		model:         "cli-model",
		baseURL:       "https://cli.example/v1",
		apiKey:        "cli-key",
		thinkingLevel: "low",
	}
	cfg := config.FileConfig{
		Connection: "config-connection",
		Connections: map[string]config.ConnectionConfig{
			"cli-connection": {
				Provider: "openai-chat",
				Model:    "profile-model",
				BaseURL:  "https://profile.example/v1",
				Protocol: "openai",
				APIKey:   "profile-key",
				Models: map[string]config.ModelConfig{
					"profile-model": {
						ContextWindow:   64000,
						MaxOutputTokens: 4096,
						ReasoningEffort: "high",
						ServiceTier:     "flex",
					},
				},
			},
			"config-connection": {Model: "config-model"},
		},
	}
	applyFileConfig(&opts, cfg, changedSet("connection", "model", "base-url", "api-key", "thinking-level"))
	if opts.connection != "cli-connection" || opts.model != "cli-model" ||
		opts.baseURL != "https://cli.example/v1" || opts.apiKey != "cli-key" {
		t.Fatalf("CLI connection flags lost: %+v", opts)
	}
	if opts.thinkingLevel != "low" {
		t.Errorf("CLI thinking level = %q, want low", opts.thinkingLevel)
	}
	if opts.contextWindow != 64000 || opts.maxOutputTokens != 4096 || opts.serviceTier != "flex" {
		t.Errorf("connection metadata should still apply: %+v", opts)
	}
}

func TestApplyFileConfig_BuiltInConnectionKeepsProviderProtocol(t *testing.T) {
	opts := cliOptions{model: "openrouter/free"}
	cfg := config.FileConfig{
		Protocol:   "openai",
		Connection: "deepseek-main",
		Connections: map[string]config.ConnectionConfig{
			"deepseek-main": {
				Provider: "deepseek",
				Model:    "deepseek-chat",
			},
		},
	}
	applyFileConfig(&opts, cfg, changedSet())
	if opts.provider != "deepseek" || opts.model != "deepseek-chat" {
		t.Fatalf("connection selection = provider %q, model %q", opts.provider, opts.model)
	}
	if opts.protocol != "" {
		t.Fatalf("protocol = %q, want empty so provider spec protocol applies", opts.protocol)
	}
	if _, name, err := provider.ResolveProvider(opts.model, opts.baseURL, opts.protocol, opts.provider, func(string) string {
		return "test-key"
	}); err != nil {
		t.Fatalf("built-in connection should resolve: %v", err)
	} else if name != "deepseek" {
		t.Fatalf("resolved provider = %q, want deepseek", name)
	}
}

func TestApplyFileConfigPrompts(t *testing.T) {
	var opts cliOptions
	cfg := config.FileConfig{Prompts: []string{"./my-prompts", "/abs/x.md"}}
	applyFileConfig(&opts, cfg, func(string) bool { return false })
	if len(opts.configPrompts) != 2 || opts.configPrompts[0] != "./my-prompts" || opts.configPrompts[1] != "/abs/x.md" {
		t.Errorf("opts.configPrompts = %v, want [./my-prompts /abs/x.md]", opts.configPrompts)
	}
}

// The tool boundary follows CLI > file > default like the other scalar flags,
// rather than the additive treatment `prompts` gets: merging would prevent a CLI
// flag from widening a boundary the config file narrowed.
func TestApplyFileConfigToolPolicy(t *testing.T) {
	t.Run("fills unset flags", func(t *testing.T) {
		var opts cliOptions
		cfg := config.FileConfig{
			AllowedTools:    []string{"read", "grep"},
			DisallowedTools: []string{"bash"},
		}
		applyFileConfig(&opts, cfg, changedSet())
		if len(opts.allowedTools) != 2 || opts.allowedTools[0] != "read" {
			t.Errorf("allowedTools = %v, want [read grep]", opts.allowedTools)
		}
		if len(opts.disallowedTools) != 1 || opts.disallowedTools[0] != "bash" {
			t.Errorf("disallowedTools = %v, want [bash]", opts.disallowedTools)
		}
	})

	t.Run("CLI replaces file value wholesale", func(t *testing.T) {
		opts := cliOptions{allowedTools: []string{"bash"}}
		cfg := config.FileConfig{AllowedTools: []string{"read"}, DisallowedTools: []string{"write"}}
		applyFileConfig(&opts, cfg, changedSet("allowed-tools"))
		if len(opts.allowedTools) != 1 || opts.allowedTools[0] != "bash" {
			t.Errorf("CLI --allowed-tools must win outright, got %v", opts.allowedTools)
		}
		if len(opts.disallowedTools) != 1 || opts.disallowedTools[0] != "write" {
			t.Errorf("unset --disallowed-tools should take the config value, got %v", opts.disallowedTools)
		}
	})

	t.Run("absent config leaves the boundary open", func(t *testing.T) {
		var opts cliOptions
		applyFileConfig(&opts, config.FileConfig{}, changedSet())
		if opts.allowedTools != nil || opts.disallowedTools != nil || opts.toolProfile != "" {
			t.Errorf("empty config must not constrain tools, got %q / %v / %v", opts.toolProfile, opts.allowedTools, opts.disallowedTools)
		}
	})

	t.Run("tool_profile config and CLI precedence", func(t *testing.T) {
		var opts cliOptions
		cfg := config.FileConfig{ToolProfile: "coding", AllowedTools: []string{"read"}}
		applyFileConfig(&opts, cfg, changedSet())
		if opts.toolProfile != "coding" || len(opts.allowedTools) != 1 {
			t.Fatalf("expected file tool_profile and allowed_tools, got %q / %v", opts.toolProfile, opts.allowedTools)
		}
		// CLI --tool-profile overrides file allowed_tools.
		opts = cliOptions{toolProfile: "bash-only"}
		applyFileConfig(&opts, cfg, changedSet("tool-profile"))
		if opts.toolProfile != "bash-only" || len(opts.allowedTools) != 0 {
			t.Fatalf("CLI --tool-profile must override file allowed_tools, got %q / %v", opts.toolProfile, opts.allowedTools)
		}
		pol, err := resolveEffectiveToolPolicy(opts)
		if err != nil || strings.Join(pol.Allow, ",") != "bash" {
			t.Fatalf("effective policy = %+v, err=%v; want allow=[bash]", pol, err)
		}
		// CLI --allowed-tools overrides profile allowlist; disallowed_tools still applies.
		opts.allowedTools = []string{"read", "bash"}
		opts.disallowedTools = []string{"bash"}
		pol, err = resolveEffectiveToolPolicy(opts)
		if err != nil || strings.Join(pol.Allow, ",") != "read,bash" || strings.Join(pol.Deny, ",") != "bash" {
			t.Fatalf("effective policy = %+v, err=%v", pol, err)
		}
		// Invalid profile fails cleanly.
		if _, err := resolveEffectiveToolPolicy(cliOptions{toolProfile: "nope"}); err == nil {
			t.Fatal("expected error for invalid tool profile")
		}
	})
}

// setupExitCode maps a bad tool policy to the usage exit code (2) and everything
// else to a runtime failure (1), so a typo is distinguishable from e.g. a
// provider-resolution error.
func TestSetupExitCode(t *testing.T) {
	if got := setupExitCode(&run.ToolPolicyError{UnknownAllowed: []string{"raed"}}); got != 2 {
		t.Errorf("setupExitCode(ToolPolicyError) = %d, want 2 (usage error)", got)
	}
	if got := setupExitCode(&run.ToolProfileError{Profile: "nope", Valid: run.ValidToolProfiles()}); got != 2 {
		t.Errorf("setupExitCode(ToolProfileError) = %d, want 2 (usage error)", got)
	}
	if got := setupExitCode(errors.New("provider boom")); got != 1 {
		t.Errorf("setupExitCode(generic) = %d, want 1", got)
	}
	if got := setupExitCode(fmt.Errorf("wrapped: %w", &run.ToolPolicyError{})); got != 2 {
		t.Errorf("setupExitCode must unwrap, got %d, want 2", got)
	}
}

// applyFileConfig always resolves the [memory]/[checkpoint]/[compaction] tables
// into opts.memory, applying defaults when they are absent.
func TestApplyFileConfig_MemoryDefaults(t *testing.T) {
	var opts cliOptions
	applyFileConfig(&opts, config.FileConfig{}, changedSet())
	if !opts.memory.Memory.Enabled || !opts.memory.Memory.ReconcileOnSearch {
		t.Errorf("memory defaults not applied: %+v", opts.memory.Memory)
	}
	if opts.memory.Memory.SearchScoreFloor != 0.15 {
		t.Errorf("search_score_floor default = %v, want 0.15", opts.memory.Memory.SearchScoreFloor)
	}
	if len(opts.memory.CheckpointThresholds) != 3 {
		t.Errorf("checkpoint thresholds default = %v, want 3 entries", opts.memory.CheckpointThresholds)
	}
	if opts.memory.MaxContext.IsSet() {
		t.Errorf("max_context should be unset by default")
	}
}

// A configured [memory]/[compaction] set overlays into opts.memory.
func TestApplyFileConfig_MemoryOverride(t *testing.T) {
	var opts cliOptions
	enabled := false
	cfg := config.FileConfig{
		Memory:     config.MemoryConfig{Enabled: &enabled},
		Compaction: config.CompactionConfig{MaxContext: "50%"},
	}
	applyFileConfig(&opts, cfg, changedSet())
	if opts.memory.Memory.Enabled {
		t.Errorf("memory.enabled=false should overlay, got true")
	}
	if got := opts.memory.MaxContext.Resolve(200000); got != 100000 {
		t.Errorf("max_context 50%% of 200000 = %d, want 100000", got)
	}
}

// TestPrintSubcommandHelp verifies the global help block documents every
// positional subcommand. These dispatch before pflag parsing, so they never
// appear in pflag's flag list on their own.
func TestPrintSubcommandHelp(t *testing.T) {
	var buf bytes.Buffer
	printSubcommandHelp(&buf)
	out := buf.String()
	if !strings.Contains(out, "Subcommands:") {
		t.Errorf("printSubcommandHelp missing Subcommands header:\n%s", out)
	}
	for _, want := range []string{
		"init", "doctor", "verify", "behavior", "provider", "session",
		"install", "list", "uninstall", "update",
	} {
		found := false
		for _, line := range strings.Split(out, "\n") {
			fields := strings.Fields(line)
			if len(fields) > 0 && fields[0] == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("printSubcommandHelp missing subcommand %q:\n%s", want, out)
		}
	}
}

func TestCommandHelpListsSubcommands(t *testing.T) {
	cmd := exec.Command("go", "run", ".", "-h")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go run -h: %v\n%s", err, output)
	}
	help := string(output)
	for _, want := range []string{
		"Subcommands:",
		"  init        ",
		"  doctor      ",
		"  verify      ",
		"  behavior    ",
		"  provider    ",
		"  session     ",
		"  install     ",
		"  list        ",
		"  uninstall   ",
		"  update      ",
		"Flags:",
		"Supported --provider names",
	} {
		if !strings.Contains(help, want) {
			t.Errorf("pigo -h output missing %q:\n%s", want, help)
		}
	}
}

func TestApplyFileConfig_Theme(t *testing.T) {
	opts := cliOptions{}
	applyFileConfig(&opts, config.FileConfig{Theme: "light"}, changedSet())
	if opts.theme != "light" {
		t.Errorf("config theme = %q, want light", opts.theme)
	}

	opts = cliOptions{theme: "dark"}
	applyFileConfig(&opts, config.FileConfig{Theme: "light"}, changedSet("theme"))
	if opts.theme != "dark" {
		t.Errorf("CLI --theme should win over config, got %q", opts.theme)
	}
}

func TestApplyFileConfig_StatusLine(t *testing.T) {
	opts := cliOptions{}
	applyFileConfig(&opts, config.FileConfig{StatusLine: config.StatusLineConfig{
		Type:    "command",
		Command: "~/.local/bin/pigo-statusline",
	}}, changedSet())
	if got := opts.statusLine.EffectiveCommand(); got != "~/.local/bin/pigo-statusline" {
		t.Fatalf("status line command = %q", got)
	}
	if opts.statusLine.RefreshInterval() != 2*time.Second {
		t.Fatalf("status line refresh = %v", opts.statusLine.RefreshInterval())
	}
}

func TestApplyFileConfig_ShowToolCalls(t *testing.T) {
	opts := cliOptions{}
	applyFileConfig(&opts, config.FileConfig{}, changedSet())
	if !opts.showToolCalls {
		t.Error("show_tool_calls should default to true")
	}
	disabled := false
	applyFileConfig(&opts, config.FileConfig{ShowToolCalls: &disabled}, changedSet())
	if opts.showToolCalls {
		t.Error("config show_tool_calls=false should disable tool display")
	}
}

func TestApplyFileConfig_PredictPrompt(t *testing.T) {
	opts := cliOptions{}
	applyFileConfig(&opts, config.FileConfig{}, changedSet())
	if opts.predictPrompt {
		t.Error("predict_prompt should default to false")
	}
	enabled := true
	applyFileConfig(&opts, config.FileConfig{PredictPrompt: &enabled}, changedSet())
	if !opts.predictPrompt {
		t.Error("config predict_prompt=true should enable prediction")
	}
}

func TestApplyFileConfig_FeatureSwitchesAndCLIOverrides(t *testing.T) {
	on := true
	cfg := config.FileConfig{
		Semantic:  config.SemanticConfig{Enabled: &on},
		Workspace: config.WorkspaceConfig{Mode: "worktree"},
		Review:    config.ReviewConfig{Enabled: &on, Level: "thorough"},
	}

	opts := cliOptions{}
	applyFileConfig(&opts, cfg, changedSet())
	if !opts.features.SemanticEnabled || opts.features.WorkspaceMode != "worktree" || !opts.features.ReviewEnabled || opts.features.ReviewLevel != "thorough" {
		t.Fatalf("unexpected features from config: %+v", opts.features)
	}

	// CLI flags override config.toml.
	opts = cliOptions{
		flagNoSemantic:  true,
		flagWorkspace:   "direct",
		flagReviewLevel: "minimal",
	}
	applyFileConfig(&opts, cfg, changedSet("no-semantic", "workspace", "review-level"))
	if opts.features.SemanticEnabled {
		t.Error("--no-semantic should override config semantic.enabled=true")
	}
	if opts.features.WorkspaceMode != "direct" || opts.features.ReviewLevel != "minimal" {
		t.Fatalf("unexpected features after CLI overrides: %+v", opts.features)
	}

	// Invalid enum value is preserved (not swallowed) so dispatch fails with exit 2.
	badCfg := config.FileConfig{
		Workspace: config.WorkspaceConfig{Mode: "bogus"},
	}
	opts = cliOptions{}
	applyFileConfig(&opts, badCfg, changedSet())
	if err := opts.features.Validate(); err == nil {
		t.Fatal("expected Validate error for invalid workspace.mode")
	}
	var out, errOut strings.Builder
	if code := dispatch(t.Context(), opts, &out, &errOut); code != 2 {
		t.Fatalf("dispatch exit code = %d, want 2 (err=%q)", code, errOut.String())
	}
}
