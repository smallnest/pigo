package headless

// Tests for the headless run driver's flag parsing. The run lifecycle (Run) is
// exercised via session/subagent tests here and provider-backed tests in
// internal/runtime; ParseOutputMode is pure and pinned directly.

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/smallnest/pigo/internal/cli/run"
	"github.com/smallnest/pigo/internal/runtime"
)

// TestParseOutputMode covers the three accepted spellings and one rejection,
// pinning the flag contract the headless driver depends on.
func TestParseOutputMode(t *testing.T) {
	cases := []struct {
		in      string
		want    runtime.HeadlessMode
		wantErr bool
	}{
		{"text", runtime.PrintMode, false},
		{"", runtime.PrintMode, false},
		{"stream-json", runtime.StreamJSONMode, false},
		{"yaml", 0, true},
	}
	for _, c := range cases {
		got, err := ParseOutputMode(c.in)
		if c.wantErr {
			if err == nil {
				t.Errorf("ParseOutputMode(%q): want error, got nil", c.in)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseOutputMode(%q): unexpected error %v", c.in, err)
		}
		if got != c.want {
			t.Errorf("ParseOutputMode(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestHeadlessSwarmErrorsAndToolPolicy(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "test-key")
	t.Setenv("PIGO_HOME", t.TempDir())

	env, err := run.SetupEnv("openrouter/free", "", "", "", "", false, true, "", nil, false, run.NewToolPolicy(nil, []string{"swarm"}), "")
	if err != nil {
		t.Fatalf("SetupEnv: %v", err)
	}
	if env.Swarm != nil {
		defer env.Swarm.Close()
	}

	// Disallowed swarm tool must fail with exit code 2 on stderr, empty stdout.
	var out, errOut bytes.Buffer
	code := Run(context.Background(), RunParams{Env: env, Prompt: "/swarm models", Model: "openrouter/free"}, &out, &errOut)
	if code != 2 {
		t.Fatalf("expected exit 2 when swarm disallowed, got %d (out=%q err=%q)", code, out.String(), errOut.String())
	}
	if out.Len() != 0 || !strings.Contains(errOut.String(), "unavailable") {
		t.Fatalf("expected error on stderr only, got out=%q err=%q", out.String(), errOut.String())
	}

	// Invalid /swarm flag returns exit code 2 on stderr, empty stdout.
	env2, err := run.SetupEnv("openrouter/free", "", "", "", "", false, true, "", nil, false, run.ToolPolicy{}, "")
	if err != nil {
		t.Fatalf("SetupEnv: %v", err)
	}
	defer env2.Swarm.Close()
	out.Reset()
	errOut.Reset()
	code = Run(context.Background(), RunParams{Env: env2, Prompt: "/swarm --bogus", Model: "openrouter/free"}, &out, &errOut)
	if code != 2 {
		t.Fatalf("expected exit 2 for bad flag, got %d (out=%q err=%q)", code, out.String(), errOut.String())
	}
	if out.Len() != 0 || !strings.Contains(errOut.String(), "unknown /swarm flag") {
		t.Fatalf("expected flag error on stderr only, got out=%q err=%q", out.String(), errOut.String())
	}
}
