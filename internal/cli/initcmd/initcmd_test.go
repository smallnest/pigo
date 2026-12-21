package initcmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smallnest/pigo/internal/cli/config"
)

func TestRunNonInteractiveWritesConnection(t *testing.T) {
	t.Setenv("DEEPSEEK_API_KEY", "")
	path := filepath.Join(t.TempDir(), "config.toml")
	var out, errOut bytes.Buffer
	code := Run([]string{
		"--path", path,
		"--connection", "deepseek-main",
		"--provider", "deepseek",
		"--model", "deepseek-chat",
		"--api-key-env", "DEEPSEEK_API_KEY",
	}, strings.NewReader(""), &out, &errOut)
	if code != 0 {
		t.Fatalf("exit code = %d, err = %q", code, errOut.String())
	}
	cfg, err := config.LoadFileConfig(path)
	if err != nil {
		t.Fatalf("LoadFileConfig: %v", err)
	}
	if cfg.Connection != "deepseek-main" {
		t.Fatalf("connection = %q", cfg.Connection)
	}
	conn := cfg.Connections["deepseek-main"]
	if conn.Provider != "deepseek" || conn.Model != "deepseek-chat" || conn.APIKeyEnv != "DEEPSEEK_API_KEY" {
		t.Fatalf("connection = %+v", conn)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("mode = %o, want 600", got)
	}
	if !strings.Contains(out.String(), "Set DEEPSEEK_API_KEY") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestRunGuidedBuiltInProvider(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	var out, errOut bytes.Buffer
	input := strings.NewReader("deepseek\ndeepseek-chat\ndeepseek-main\n\n")
	code := Run([]string{"--path", path}, input, &out, &errOut)
	if code != 0 {
		t.Fatalf("exit code = %d, err = %q", code, errOut.String())
	}
	cfg, err := config.LoadFileConfig(path)
	if err != nil {
		t.Fatalf("LoadFileConfig: %v", err)
	}
	conn := cfg.Connections["deepseek-main"]
	if conn.Provider != "deepseek" || conn.Model != "deepseek-chat" || conn.APIKeyEnv != "DEEPSEEK_API_KEY" {
		t.Fatalf("connection = %+v", conn)
	}
	if !strings.Contains(out.String(), "Built-in providers:") {
		t.Fatalf("guided output missing provider hint: %q", out.String())
	}
}

func TestRunGuidedCustomProvider(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	var out, errOut bytes.Buffer
	input := strings.NewReader("custom\nanthropic\nhttps://llm.example.com/v1\ninternal-claude\ncompany-gateway\nCOMPANY_LLM_KEY\n")
	code := Run([]string{"--path", path}, input, &out, &errOut)
	if code != 0 {
		t.Fatalf("exit code = %d, err = %q", code, errOut.String())
	}
	cfg, err := config.LoadFileConfig(path)
	if err != nil {
		t.Fatalf("LoadFileConfig: %v", err)
	}
	conn := cfg.Connections["company-gateway"]
	if conn.Provider != "openai-chat" || conn.Protocol != "anthropic" ||
		conn.BaseURL != "https://llm.example.com/v1" || conn.Model != "internal-claude" ||
		conn.APIKeyEnv != "COMPANY_LLM_KEY" {
		t.Fatalf("connection = %+v", conn)
	}
}

func TestRunOverwriteRequiresConfirmationAndBacksUp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("model = \"old\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	code := Run([]string{"--path", path}, strings.NewReader("n\n"), &out, &errOut)
	if code != 0 {
		t.Fatalf("declined overwrite exit code = %d, err = %q", code, errOut.String())
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(original) != "model = \"old\"\n" {
		t.Fatalf("declined overwrite changed file: %q", original)
	}

	out.Reset()
	errOut.Reset()
	code = Run([]string{
		"--path", path,
		"--force",
		"--connection", "deepseek-main",
		"--provider", "deepseek",
		"--model", "deepseek-chat",
		"--api-key-env", "DEEPSEEK_API_KEY",
	}, strings.NewReader(""), &out, &errOut)
	if code != 0 {
		t.Fatalf("forced overwrite exit code = %d, err = %q", code, errOut.String())
	}
	backup, err := os.ReadFile(path + ".bak")
	if err != nil {
		t.Fatalf("backup missing: %v", err)
	}
	if string(backup) != "model = \"old\"\n" {
		t.Fatalf("backup contents = %q", backup)
	}
	cfg, err := config.LoadFileConfig(path)
	if err != nil {
		t.Fatalf("LoadFileConfig after overwrite: %v", err)
	}
	if cfg.Connections["deepseek-main"].Model != "deepseek-chat" {
		t.Fatalf("overwritten config = %+v", cfg.Connections)
	}
}

func TestRunExistingConfigWithoutInputFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("model = \"old\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	code := Run([]string{"--path", path}, strings.NewReader(""), &out, &errOut)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1, err = %q", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), "--force") {
		t.Fatalf("errOut = %q, want --force hint", errOut.String())
	}
}

func TestRunRejectsInvalidInputs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	tests := []struct {
		name string
		args []string
		want string
	}{
		{
			name: "unknown provider",
			args: []string{"--path", path, "--provider", "nope", "--model", "m", "--connection", "c"},
			want: "unknown provider",
		},
		{
			name: "invalid custom protocol",
			args: []string{"--path", path, "--provider", "custom", "--protocol", "bogus", "--base-url", "https://x.example/v1", "--model", "m", "--connection", "c"},
			want: "invalid protocol",
		},
		{
			name: "conflicting built-in protocol",
			args: []string{"--path", path, "--provider", "openai", "--protocol", "anthropic", "--model", "m", "--connection", "c"},
			want: "uses protocol",
		},
		{
			name: "invalid base URL",
			args: []string{"--path", path, "--provider", "custom", "--protocol", "openai", "--base-url", "not-a-url", "--model", "m", "--connection", "c"},
			want: "base_url",
		},
		{
			name: "invalid connection name",
			args: []string{"--path", path, "--provider", "deepseek", "--model", "m", "--connection", "bad.name"},
			want: "invalid connection name",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			code := Run(tt.args, strings.NewReader(""), &out, &errOut)
			if code != 2 {
				t.Fatalf("exit code = %d, want 2, err = %q", code, errOut.String())
			}
			if !strings.Contains(errOut.String(), tt.want) {
				t.Fatalf("errOut = %q, want %q", errOut.String(), tt.want)
			}
		})
	}
}

func TestRunAPIKeyEnvNoneOmitted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	var out, errOut bytes.Buffer
	code := Run([]string{
		"--path", path,
		"--connection", "local",
		"--provider", "custom",
		"--model", "local-model",
		"--base-url", "http://localhost:11434/v1",
		"--protocol", "openai",
		"--api-key-env", "none",
	}, strings.NewReader(""), &out, &errOut)
	if code != 0 {
		t.Fatalf("exit code = %d, err = %q", code, errOut.String())
	}
	cfg, err := config.LoadFileConfig(path)
	if err != nil {
		t.Fatalf("LoadFileConfig: %v", err)
	}
	if cfg.Connections["local"].APIKeyEnv != "" {
		t.Fatalf("api_key_env = %q, want empty", cfg.Connections["local"].APIKeyEnv)
	}
}
