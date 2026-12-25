package run

// Coverage for the hook-resolution seam shared by every driver and the /hooks
// command:
//   - global config.toml [hooks] always apply (user-owned file),
//   - project ./.pigo/config.json hooks apply only in a trusted directory,
//   - layers append-merge in firing order (global config.json < config.toml <
//     project) so a later layer never displaces an earlier hook,
//   - /hooks lists exactly what will fire, with its source, and can filter.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smallnest/pigo/internal/cli/config"
	"github.com/smallnest/pigo/internal/hooks"
	"github.com/smallnest/pigo/internal/runtime"
)

// isolateHookConfig points every hook-config source at fresh temp dirs so a
// developer's real config never leaks into the test.
func isolateHookConfig(t *testing.T) (pigoHome, xdgConfigHome string) {
	t.Helper()
	pigoHome = t.TempDir()
	xdgConfigHome = t.TempDir()
	t.Setenv("PIGO_HOME", pigoHome)
	t.Setenv("XDG_CONFIG_HOME", xdgConfigHome)
	return pigoHome, xdgConfigHome
}

func writeGlobalJSONHooks(t *testing.T, pigoHome, event, command string) {
	t.Helper()
	body := `{"hooks":{"` + event + `":[{"hooks":[{"type":"command","command":` + quoteJSON(command) + `}]}]}}`
	if err := os.WriteFile(filepath.Join(pigoHome, "config.json"), []byte(body), 0o600); err != nil {
		t.Fatalf("write global config.json: %v", err)
	}
}

func writeGlobalTOMLHooks(t *testing.T, xdgConfigHome, event, command string) {
	t.Helper()
	dir := filepath.Join(xdgConfigHome, "pigo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	body := "[hooks]\n[[hooks." + event + "]]\n[[hooks." + event + ".hooks]]\ntype = \"command\"\ncommand = " + quoteTOML(command) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o600); err != nil {
		t.Fatalf("write config.toml: %v", err)
	}
}

func writeProjectJSONHooks(t *testing.T, cwd, event, command string) {
	t.Helper()
	dir := filepath.Join(cwd, ".pigo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir project config dir: %v", err)
	}
	body := `{"hooks":{"` + event + `":[{"hooks":[{"type":"command","command":` + quoteJSON(command) + `}]}]}}`
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(body), 0o600); err != nil {
		t.Fatalf("write project config.json: %v", err)
	}
}

func quoteJSON(s string) string { return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"` }
func quoteTOML(s string) string { return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"` }

func TestResolveHookSetMergesConfigTomlAndProject(t *testing.T) {
	pigoHome, xdgConfigHome := isolateHookConfig(t)
	cwd := t.TempDir()

	writeGlobalJSONHooks(t, pigoHome, "PreToolUse", "echo global-json")
	writeGlobalTOMLHooks(t, xdgConfigHome, "PreToolUse", "echo global-toml")
	writeProjectJSONHooks(t, cwd, "PreToolUse", "echo project")

	// Untrusted: project hooks must NOT load; both global sources must.
	set, err := ResolveHookSet(cwd, false)
	if err != nil {
		t.Fatalf("ResolveHookSet(untrusted): %v", err)
	}
	cmds := hookCommands(set, "PreToolUse")
	want := []string{"echo global-json", "echo global-toml"}
	if len(cmds) != len(want) {
		t.Fatalf("untrusted commands = %v, want %v", cmds, want)
	}
	for i := range want {
		if cmds[i] != want[i] {
			t.Fatalf("untrusted commands = %v, want %v", cmds, want)
		}
	}

	// Trusted: project hooks append after both globals.
	set, err = ResolveHookSet(cwd, true)
	if err != nil {
		t.Fatalf("ResolveHookSet(trusted): %v", err)
	}
	cmds = hookCommands(set, "PreToolUse")
	want = append(want, "echo project")
	if len(cmds) != len(want) {
		t.Fatalf("trusted commands = %v, want %v", cmds, want)
	}
	for i := range want {
		if cmds[i] != want[i] {
			t.Fatalf("trusted commands = %v, want %v", cmds, want)
		}
	}
}

func TestResolveHookSetTOMLPromptHook(t *testing.T) {
	_, xdgConfigHome := isolateHookConfig(t)
	dir := filepath.Join(xdgConfigHome, "pigo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	body := "[hooks]\n[[hooks.UserPromptSubmit]]\n[[hooks.UserPromptSubmit.hooks]]\ntype = \"prompt\"\nprompt = \"is this ok?\"\ntimeout = 7\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o600); err != nil {
		t.Fatalf("write config.toml: %v", err)
	}
	set, err := ResolveHookSet(t.TempDir(), false)
	if err != nil {
		t.Fatalf("ResolveHookSet: %v", err)
	}
	matchers := set["UserPromptSubmit"]
	if len(matchers) != 1 || len(matchers[0].Hooks) != 1 {
		t.Fatalf("unexpected matchers: %+#v", matchers)
	}
	h := matchers[0].Hooks[0]
	if h.EffectiveType() != hooks.PromptType || h.Prompt != "is this ok?" || h.TimeoutSeconds() != 7 {
		t.Fatalf("unexpected hook: %+v", h)
	}
}

func TestResolveHookLayersSources(t *testing.T) {
	pigoHome, xdgConfigHome := isolateHookConfig(t)
	cwd := t.TempDir()
	writeGlobalJSONHooks(t, pigoHome, "PreToolUse", "echo global-json")
	writeGlobalTOMLHooks(t, xdgConfigHome, "Stop", "echo global-toml")
	writeProjectJSONHooks(t, cwd, "PostToolUse", "echo project")

	layers, err := ResolveHookLayers(cwd, true)
	if err != nil {
		t.Fatalf("ResolveHookLayers: %v", err)
	}
	if len(layers) != 3 {
		t.Fatalf("layers = %d, want 3: %+v", len(layers), layers)
	}
	wantSources := []string{"global config.json", "global config.toml", "project config.json"}
	for i, want := range wantSources {
		if layers[i].Source != want {
			t.Fatalf("layer %d source = %q, want %q", i, layers[i].Source, want)
		}
	}

	// Untrusted drops the project layer only.
	layers, err = ResolveHookLayers(cwd, false)
	if err != nil {
		t.Fatalf("ResolveHookLayers(untrusted): %v", err)
	}
	if len(layers) != 2 {
		t.Fatalf("untrusted layers = %d, want 2", len(layers))
	}
}

func TestResolveHookSetMalformedTomlIsError(t *testing.T) {
	_, xdgConfigHome := isolateHookConfig(t)
	dir := filepath.Join(xdgConfigHome, "pigo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[hooks\nbroken"), 0o600); err != nil {
		t.Fatalf("write config.toml: %v", err)
	}
	if _, err := ResolveHookSet(t.TempDir(), false); err == nil {
		t.Fatal("expected error for malformed config.toml")
	}
}

func TestFormatHooksReportListsSourcesAndFilters(t *testing.T) {
	pigoHome, xdgConfigHome := isolateHookConfig(t)
	cwd := t.TempDir()
	writeGlobalJSONHooks(t, pigoHome, "PreToolUse", "echo global-json")
	writeGlobalTOMLHooks(t, xdgConfigHome, "UserPromptSubmit", "echo global-toml")
	writeProjectJSONHooks(t, cwd, "Stop", "echo project")

	report := FormatHooksReport(cwd, false, "")
	if !strings.Contains(report, "Effective hooks (2)") {
		t.Fatalf("report missing header: %s", report)
	}
	if !strings.Contains(report, "PreToolUse") || !strings.Contains(report, "global-json") || !strings.Contains(report, "from global config.json") {
		t.Fatalf("report missing global json hook: %s", report)
	}
	if !strings.Contains(report, "UserPromptSubmit") || !strings.Contains(report, "from global config.toml") {
		t.Fatalf("report missing toml hook: %s", report)
	}
	if strings.Contains(report, "project") {
		t.Fatalf("untrusted report leaked project hook: %s", report)
	}

	// Trusted adds the project hook.
	report = FormatHooksReport(cwd, true, "")
	if !strings.Contains(report, "from project config.json") {
		t.Fatalf("trusted report missing project hook: %s", report)
	}

	// Event-name filter narrows to one event.
	filtered := FormatHooksReport(cwd, true, "PreToolUse")
	if !strings.Contains(filtered, "global-json") || strings.Contains(filtered, "global-toml") {
		t.Fatalf("event filter wrong: %s", filtered)
	}

	// Free-text filter matches the command body.
	byCmd := FormatHooksReport(cwd, true, "global-toml")
	if !strings.Contains(byCmd, "global-toml") || strings.Contains(byCmd, "global-json") {
		t.Fatalf("text filter wrong: %s", byCmd)
	}

	// A filter matching nothing says so.
	none := FormatHooksReport(cwd, true, "no-such-hook-xyz")
	if !strings.Contains(none, "No hooks match") {
		t.Fatalf("expected no-match message, got %s", none)
	}
}

func TestFormatHooksReportEmpty(t *testing.T) {
	isolateHookConfig(t)
	report := FormatHooksReport(t.TempDir(), false, "")
	if !strings.Contains(report, "No hooks configured") {
		t.Fatalf("expected empty report, got %s", report)
	}
}

func TestRegisterHooksCommand(t *testing.T) {
	pigoHome, _ := isolateHookConfig(t)
	cwd := t.TempDir()
	writeGlobalJSONHooks(t, pigoHome, "PreToolUse", "echo hi")

	reg := runtime.NewSlashRegistry()
	RegisterHooksCommand(reg, cwd, false)
	cmd, ok := reg.Lookup("hooks")
	if !ok {
		t.Fatal("/hooks not registered")
	}
	if cmd.Action == nil {
		t.Fatal("/hooks has no Action")
	}
	out := cmd.Action("")
	if !strings.Contains(out, "echo hi") {
		t.Fatalf("action output = %q, want hook listed", out)
	}

	// A nil registry must not panic.
	RegisterHooksCommand(nil, cwd, false)
}

// hookCommands returns the command bodies of the command-type hooks under event,
// in firing order.
func hookCommands(set hooks.HookSet, event string) []string {
	var out []string
	for _, m := range set[event] {
		for _, h := range m.Hooks {
			if h.EffectiveType() == hooks.CommandType {
				out = append(out, h.Command)
			}
		}
	}
	return out
}

// Compile-time guard that config.toml's hooks field stays the hooks.HookSet
// shape the resolution seam consumes.
var _ hooks.HookSet = config.FileConfig{}.Hooks
