package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/smallnest/pigo/internal/cli/config"
	"github.com/smallnest/pigo/internal/cli/ui"
)

func TestDefaultThemeRenders(t *testing.T) {
	th := DefaultTheme()

	cases := map[string]string{
		"user":       th.User.Render("hi"),
		"assistant":  th.Assistant.Render("ok"),
		"system":     th.System.Render("note"),
		"toolHeader": th.ToolHeader.Render("Bash"),
		"toolBody":   th.ToolBody.Render("output"),
		"section":    th.Section.Render("Response"),
		"statusBar":  th.StatusBar.Render("status"),
		"accent":     th.Accent.Render("file.go"),
		"error":      th.Error.Render("boom"),
		"warn":       th.Warn.Render("careful"),
		"success":    th.Success.Render("done"),
	}
	for name, got := range cases {
		if got == "" {
			t.Errorf("style %s rendered empty output", name)
		}
	}
}

func TestWrapToWidthDisplayWidth(t *testing.T) {
	// Mix double-width CJK, an emoji, and ASCII.
	const input = "你好world世界🚀测试abc"
	const width = 6

	wrapped := WrapToWidth(input, width)

	// Reassembling the wrapped lines (minus the inserted newlines) must equal
	// the original: nothing is dropped or split inside a rune.
	if got := strings.ReplaceAll(wrapped, "\n", ""); got != input {
		t.Fatalf("wrap altered content: got %q want %q", got, input)
	}

	for _, line := range strings.Split(wrapped, "\n") {
		if w := ui.Width(line); w > width {
			t.Errorf("line %q has display width %d > %d", line, w, width)
		}
		// Guard against a mid-rune cut producing invalid UTF-8.
		if !isValidBoundary(line) {
			t.Errorf("line %q was cut inside a multibyte rune", line)
		}
	}
}

func TestWrapToWidthPreservesNewlines(t *testing.T) {
	out := WrapToWidth("ab\ncd", 10)
	if out != "ab\ncd" {
		t.Fatalf("wrap collapsed existing newlines: got %q", out)
	}
}

func TestWrapToWidthNonPositive(t *testing.T) {
	const s = "你好world"
	if got := WrapToWidth(s, 0); got != s {
		t.Errorf("width<=0 should return input unchanged, got %q", got)
	}
}

func TestTruncateToWidth(t *testing.T) {
	tests := []struct {
		name  string
		in    string
		width int
	}{
		{"cjk", "你好世界测试内容很长", 6},
		{"emoji", "🚀🚀🚀🚀🚀🚀", 5},
		{"mixed", "abc你好def世界🚀tail", 8},
		{"ascii", "helloworld", 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := TruncateToWidth(tt.in, tt.width)
			if w := ui.Width(got); w > tt.width {
				t.Errorf("truncated %q to display width %d > %d (result %q)", tt.in, w, tt.width, got)
			}
			if !isValidBoundary(got) {
				t.Errorf("truncation cut inside a multibyte rune: %q", got)
			}
			// It must actually be a truncation: contain the ellipsis when the
			// input was wider than the budget.
			if ui.Width(tt.in) > tt.width && !strings.Contains(got, ellipsis) {
				t.Errorf("expected ellipsis in truncated result, got %q", got)
			}
		})
	}
}

func TestTruncateToWidthNoTruncationNeeded(t *testing.T) {
	const s = "你好"
	if got := TruncateToWidth(s, 10); got != s {
		t.Errorf("short string should be returned unchanged, got %q", got)
	}
}

func TestTruncateToWidthNonPositive(t *testing.T) {
	if got := TruncateToWidth("你好", 0); got != "" {
		t.Errorf("width<=0 should return empty string, got %q", got)
	}
}

// isValidBoundary reports whether s contains no invalid UTF-8, which would be
// the tell-tale of a cut inside a multibyte rune.
func isValidBoundary(s string) bool {
	return strings.ToValidUTF8(s, "�") == s
}

func TestBuiltinThemesResolve(t *testing.T) {
	names := ThemeNames()
	want := []string{"default", "dark", "light", "high-contrast"}
	if len(names) != len(want) {
		t.Fatalf("ThemeNames() = %v, want %v", names, want)
	}
	for i, name := range want {
		if names[i] != name {
			t.Errorf("ThemeNames()[%d] = %q, want %q", i, names[i], name)
		}
	}
	for _, name := range names {
		th, ok := LookupTheme(name)
		if !ok {
			t.Errorf("LookupTheme(%q) failed", name)
			continue
		}
		if th.Name != name {
			t.Errorf("LookupTheme(%q).Name = %q", name, th.Name)
		}
		if th.Success.Render("ok") == "" {
			t.Errorf("theme %q rendered empty success style", name)
		}
	}
	light, _ := LookupTheme("light")
	if light.Dark {
		t.Error("light theme should not be Dark")
	}
	dark, _ := LookupTheme("DARK")
	if !dark.Dark || dark.Name != "dark" {
		t.Errorf("case-insensitive dark lookup = %+v", dark)
	}
	if _, ok := LookupTheme("nope"); ok {
		t.Error("unknown theme should not resolve")
	}
	if got := ResolveTheme("nope"); got.Name != "default" {
		t.Errorf("ResolveTheme(unknown) = %q, want default", got.Name)
	}
}

func TestNewModelUsesConfiguredTheme(t *testing.T) {
	m := NewModel(Options{Theme: "light"})
	if m.theme.Name != "light" {
		t.Fatalf("model theme = %q, want light", m.theme.Name)
	}
	if m.statusBar.theme.Name != "light" || m.menu.theme.Name != "light" || m.spinner.theme.Name != "light" || m.transcript.theme.Name != "light" {
		t.Fatalf("configured theme not propagated to components")
	}
}

func TestSlashThemeListsThemes(t *testing.T) {
	m := NewModel(Options{})
	m.themeConfigPath = filepath.Join(t.TempDir(), "config.toml")
	next, _ := m.runSlash("/theme")
	got := next.(Model)
	joined := strings.Join(blockTexts(got.transcript), "\n")
	for _, want := range []string{"theme: default", "default", "dark", "light", "high-contrast", "/theme <name>"} {
		if !strings.Contains(joined, want) {
			t.Errorf("/theme output missing %q:\n%s", want, joined)
		}
	}
	if got.theme.Name != "default" {
		t.Errorf("bare /theme changed theme to %q", got.theme.Name)
	}
	if _, err := os.Stat(m.themeConfigPath); !os.IsNotExist(err) {
		t.Errorf("bare /theme should not write config, stat err = %v", err)
	}
}

func TestSlashThemeUnknownLeavesThemeUnchanged(t *testing.T) {
	m := NewModel(Options{})
	m.themeConfigPath = filepath.Join(t.TempDir(), "config.toml")
	next, _ := m.runSlash("/theme bogus")
	got := next.(Model)
	if got.theme.Name != "default" {
		t.Errorf("invalid theme changed active theme to %q", got.theme.Name)
	}
	joined := strings.Join(blockTexts(got.transcript), "\n")
	if !strings.Contains(joined, `unknown theme "bogus"`) {
		t.Errorf("expected unknown-theme notice, got:\n%s", joined)
	}
	if _, err := os.Stat(m.themeConfigPath); !os.IsNotExist(err) {
		t.Errorf("invalid theme should not write config, stat err = %v", err)
	}
}

func TestSlashThemeSwitchesRepaintsAndPersists(t *testing.T) {
	m := NewModel(Options{Model: "test-model"})
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	m.themeConfigPath = cfgPath
	m = apply(t, m, tea.WindowSizeMsg{Width: 80, Height: 20})
	m.transcript.addBanner(renderBanner(m.theme, m.opts, m.cwd))
	m.transcript.addUser("hello")
	beforeStatus := m.statusBar.Render(80)
	beforeTranscript := m.transcript.renderAll()

	next, _ := m.runSlash("/theme light")
	got := next.(Model)
	if got.theme.Name != "light" {
		t.Fatalf("theme = %q, want light", got.theme.Name)
	}
	for name, themeName := range map[string]string{
		"transcript": got.transcript.theme.Name,
		"statusBar":  got.statusBar.theme.Name,
		"menu":       got.menu.theme.Name,
		"spinner":    got.spinner.theme.Name,
	} {
		if themeName != "light" {
			t.Errorf("%s theme = %q, want light", name, themeName)
		}
	}
	if got.statusBar.palette() != lightStatusPalette {
		t.Error("status bar palette was not switched to the light theme")
	}
	if afterStatus := got.statusBar.Render(80); afterStatus == beforeStatus {
		t.Error("status bar output did not repaint after theme switch")
	}
	if afterTranscript := got.transcript.renderAll(); afterTranscript == beforeTranscript {
		t.Error("transcript output did not repaint after theme switch")
	}
	cfg, err := config.LoadFileConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadFileConfig: %v", err)
	}
	if cfg.Theme != "light" {
		t.Fatalf("persisted config theme = %q, want light", cfg.Theme)
	}
	joined := strings.Join(blockTexts(got.transcript), "\n")
	if !strings.Contains(joined, "theme switched to light") {
		t.Errorf("missing switch notice:\n%s", joined)
	}
}
