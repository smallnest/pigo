package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestDecodeFileConfigReportsUnknownKeys(t *testing.T) {
	cfg, unknown, err := DecodeFileConfig([]byte(`
modle = "typo"

[connections.deepseek]
provider = "deepseek"
modle = "typo"
`))
	if err != nil {
		t.Fatalf("DecodeFileConfig: %v", err)
	}
	if cfg.Connections["deepseek"].Provider != "deepseek" {
		t.Fatalf("decoded connection = %+v", cfg.Connections["deepseek"])
	}
	want := []string{"connections.deepseek.modle", "modle"}
	if !reflect.DeepEqual(unknown, want) {
		t.Fatalf("unknown keys = %v, want %v", unknown, want)
	}
}

func TestQuoteTOMLString(t *testing.T) {
	got := QuoteTOMLString("a\"b\\c\nnext")
	if got != `"a\"b\\c\nnext"` {
		t.Fatalf("QuoteTOMLString = %s", got)
	}
}

func TestValidateBaseURL(t *testing.T) {
	for _, valid := range []string{"https://llm.example.com/v1", "http://localhost:11434/v1"} {
		if err := ValidateBaseURL(valid); err != nil {
			t.Errorf("ValidateBaseURL(%q) = %v, want nil", valid, err)
		}
	}
	for _, invalid := range []string{"", "llm.example.com/v1", "ftp://example.com", "https://", "https://exa mple.com"} {
		if err := ValidateBaseURL(invalid); err == nil {
			t.Errorf("ValidateBaseURL(%q) = nil, want error", invalid)
		}
	}
}

func TestValidateConnectionName(t *testing.T) {
	for _, valid := range []string{"deepseek", "company-gateway", "team_1"} {
		if err := ValidateConnectionName(valid); err != nil {
			t.Errorf("ValidateConnectionName(%q) = %v, want nil", valid, err)
		}
	}
	for _, invalid := range []string{"", "bad.name", "with space", "quote\"name"} {
		if err := ValidateConnectionName(invalid); err == nil {
			t.Errorf("ValidateConnectionName(%q) = nil, want error", invalid)
		}
	}
}

func TestWriteFileAndBackupFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "config.toml")
	if err := WriteFile(path, []byte("model = \"first\"\n")); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("mode = %o, want 600", got)
	}
	backup, err := BackupFile(path, []byte("model = \"first\"\n"))
	if err != nil {
		t.Fatalf("BackupFile: %v", err)
	}
	if backup != path+".bak" {
		t.Fatalf("backup = %q, want %q", backup, path+".bak")
	}
	data, err := os.ReadFile(backup)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "first") {
		t.Fatalf("backup contents = %q", data)
	}
}
