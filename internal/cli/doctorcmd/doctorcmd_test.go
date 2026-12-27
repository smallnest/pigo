package doctorcmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeDoctorConfig(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func runDoctor(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := Run(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestRunValidConfig(t *testing.T) {
	path := writeDoctorConfig(t, `
connection = "deepseek"

[connections.deepseek]
provider = "deepseek"
model = "deepseek-chat"
api_key_env = "DEEPSEEK_API_KEY"
`, 0o600)

	code, out, errOut := runDoctor(t, "--path", path)
	if code != 0 {
		t.Fatalf("code = %d, out = %q, err = %q", code, out, errOut)
	}
	if !strings.Contains(out, "OK") {
		t.Fatalf("out = %q", out)
	}
}

func TestRunMissingConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.toml")
	code, out, _ := runDoctor(t, "--path", path)
	if code != 1 || !strings.Contains(out, "pigo init") {
		t.Fatalf("code = %d, out = %q", code, out)
	}
}

func TestRunFixesPermissionAndUniqueConnection(t *testing.T) {
	path := writeDoctorConfig(t, `
connection = "old"

[connections.deepseek]
provider = "deepseek"
model = "deepseek-chat"
`, 0o644)

	code, out, errOut := runDoctor(t, "--path", path, "--fix")
	if code != 0 {
		t.Fatalf("code = %d, out = %q, err = %q", code, out, errOut)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 600", info.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `connection = "deepseek"`) {
		t.Fatalf("repaired config = %q", data)
	}
	if _, err := os.Stat(path + ".bak"); err != nil {
		t.Fatalf("backup missing: %v", err)
	}
}

func TestRunFixesBuiltInProtocolConflict(t *testing.T) {
	path := writeDoctorConfig(t, `
[connections.deepseek]
provider = "deepseek"
protocol = "openai"
model = "deepseek-chat"
`, 0o600)

	code, out, errOut := runDoctor(t, "--path", path, "--fix")
	if code != 0 {
		t.Fatalf("code = %d, out = %q, err = %q", code, out, errOut)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "protocol") {
		t.Fatalf("protocol was not removed: %q", data)
	}
}

func TestRunDoesNotFixBrokenTOML(t *testing.T) {
	path := writeDoctorConfig(t, "[connections.foo\nprovider = \"deepseek\"\n", 0o644)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	code, out, _ := runDoctor(t, "--path", path, "--fix")
	if code != 1 || !strings.Contains(out, "invalid TOML") {
		t.Fatalf("code = %d, out = %q", code, out)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(original) {
		t.Fatalf("broken TOML changed from %q to %q", original, after)
	}
}

func TestRunReportsSecretsWithoutPrintingValues(t *testing.T) {
	path := writeDoctorConfig(t, `
[connections.custom]
provider = "openai-chat"
base_url = "https://llm.example.com/v1"
api_key = "sk-super-secret"
api_key_env = "BAD NAME"
`, 0o600)

	code, out, _ := runDoctor(t, "--path", path)
	if code != 1 {
		t.Fatalf("code = %d, out = %q", code, out)
	}
	if strings.Contains(out, "sk-super-secret") {
		t.Fatalf("secret leaked in output: %q", out)
	}
	if !strings.Contains(out, "api_key_env") {
		t.Fatalf("missing api_key_env diagnostic: %q", out)
	}
}

func TestRunValidatesFeatureEnumsAndBounds(t *testing.T) {
	path := writeDoctorConfig(t, `
connection = "deepseek"

[connections.deepseek]
provider = "deepseek"
model = "deepseek-chat"

[workspace]
mode = "invalid"

[review]
level = "bogus"
`, 0o600)

	code, out, _ := runDoctor(t, "--path", path)
	if code != 1 {
		t.Fatalf("code = %d, out = %q", code, out)
	}
	for _, want := range []string{"workspace.mode", "review.level"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in doctor output:\n%s", want, out)
		}
	}

	code, out, errOut := runDoctor(t, "--path", path, "--fix")
	if code != 0 {
		t.Fatalf("fix code = %d, out = %q, err = %q", code, out, errOut)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `mode = "direct"`) || !strings.Contains(string(data), `level = "standard"`) {
		t.Fatalf("expected fixed defaults, got %q", data)
	}
}

func TestDoctorValidatesToolProfile(t *testing.T) {
	path := writeDoctorConfig(t, `
connection = "deepseek"
tool_profile = "bogus"

[connections.deepseek]
provider = "deepseek"
model = "deepseek-chat"
`, 0o600)

	code, out, _ := runDoctor(t, "--path", path)
	if code != 1 || !strings.Contains(out, "invalid tool_profile") {
		t.Fatalf("expected invalid tool_profile error, code=%d out=%q", code, out)
	}
	code, out, errOut := runDoctor(t, "--path", path, "--fix")
	if code != 0 {
		t.Fatalf("fix code=%d out=%q err=%q", code, out, errOut)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "tool_profile") {
		t.Fatalf("expected invalid tool_profile removed, got %q", data)
	}
}
