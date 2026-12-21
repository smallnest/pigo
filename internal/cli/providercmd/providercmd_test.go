package providercmd

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestConfig(t *testing.T, content string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", root)
	path := filepath.Join(root, "pigo")
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "config.toml"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRunListAndStatusHideCredentials(t *testing.T) {
	writeTestConfig(t, `
[connections.company]
provider = "openai-chat"
model = "internal-coder"
base_url = "https://llm.example/v1"
api_key = "super-secret"
protocol = "openai"
`)
	var out, errOut bytes.Buffer
	if code := Run([]string{"list"}, &out, &errOut); code != 0 {
		t.Fatalf("list exit code = %d, err = %q", code, errOut.String())
	}
	if got := out.String(); !strings.Contains(got, "company\topenai-chat\tinternal-coder") {
		t.Fatalf("list output = %q", got)
	}
	if strings.Contains(out.String(), "super-secret") {
		t.Fatalf("list leaked API key: %q", out.String())
	}

	out.Reset()
	errOut.Reset()
	if code := Run([]string{"status"}, &out, &errOut); code != 0 {
		t.Fatalf("status exit code = %d, err = %q", code, errOut.String())
	}
	if got := out.String(); !strings.Contains(got, "company\topenai\t") || !strings.Contains(got, "configured") {
		t.Fatalf("status output = %q", got)
	}
	if strings.Contains(out.String(), "super-secret") {
		t.Fatalf("status leaked API key: %q", out.String())
	}
}

func TestRunModelsUsesConnectionEndpoint(t *testing.T) {
	var gotPath, gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		fmt.Fprint(w, `{"data":[{"id":"z-model"},{"id":"a-model"},{"id":"z-model"}]}`)
	}))
	defer server.Close()
	writeTestConfig(t, fmt.Sprintf(`
[connections.gateway]
provider = "openai-chat"
model = "default"
base_url = %q
api_key = "secret"
protocol = "openai"
`, server.URL))

	var out, errOut bytes.Buffer
	if code := Run([]string{"models", "gateway"}, &out, &errOut); code != 0 {
		t.Fatalf("models exit code = %d, err = %q", code, errOut.String())
	}
	if gotPath != "/models" || gotAuth != "Bearer secret" {
		t.Fatalf("request path/auth = %q / %q", gotPath, gotAuth)
	}
	if out.String() != "a-model\nz-model\n" {
		t.Fatalf("models output = %q", out.String())
	}
}

func TestRunCheckAnthropicAndHTTPFailure(t *testing.T) {
	var gotPath, gotKey, gotVersion string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotKey = r.Header.Get("x-api-key")
		gotVersion = r.Header.Get("anthropic-version")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	writeTestConfig(t, fmt.Sprintf(`
[connections.anthropic]
provider = "anthropic"
base_url = %q
api_key = "anthropic-secret"
`, server.URL))

	var out, errOut bytes.Buffer
	if code := Run([]string{"check", "anthropic"}, &out, &errOut); code != 0 {
		t.Fatalf("check exit code = %d, err = %q", code, errOut.String())
	}
	if gotPath != "/v1/models" || gotKey != "anthropic-secret" || gotVersion != "2023-06-01" {
		t.Fatalf("anthropic request = path %q key %q version %q", gotPath, gotKey, gotVersion)
	}

	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusBadGateway)
	}))
	defer failing.Close()
	writeTestConfig(t, fmt.Sprintf(`
[connections.gateway]
provider = "openai-chat"
base_url = %q
`, failing.URL))
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"check", "gateway"}, &out, &errOut); code != 1 {
		t.Fatalf("failed check exit code = %d, want 1, err = %q", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), "HTTP 502") {
		t.Fatalf("failed check error = %q", errOut.String())
	}
}

func TestRunUnknownConnection(t *testing.T) {
	writeTestConfig(t, "[connections.one]\nprovider = \"openai-chat\"\nbase_url = \"https://example.com/v1\"\n")
	var out, errOut bytes.Buffer
	if code := Run([]string{"check", "missing"}, &out, &errOut); code != 2 {
		t.Fatalf("unknown connection exit code = %d, want 2", code)
	}
	if !strings.Contains(errOut.String(), `unknown connection "missing"`) {
		t.Fatalf("unknown connection error = %q", errOut.String())
	}
}
