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

func TestTruncateToWidthANSISafe(t *testing.T) {
	th := DefaultTheme()
	styled := th.Spinner.Render("✻ Working on a very long styled task description")
	got := TruncateToWidth(styled, 12)
	if w := ui.Width(got); w > 12 {
		t.Fatalf("ANSI truncated width = %d (>12): %q", w, got)
	}
	if !strings.HasSuffix(got, ansiReset) {
		t.Fatalf("ANSI truncated string must reset styling at end: %q", got)
	}
	if !strings.Contains(stripANSI(got), ellipsis) {
		t.Fatalf("expected ellipsis in ANSI truncated text: %q", stripANSI(got))
	}
	if narrow := TruncateToWidth(styled, 1); ui.Width(narrow) > 1 {
		t.Fatalf("width=1 ANSI truncated width = %d (>1): %q", ui.Width(narrow), narrow)
	}
}

func TestWrapToWidthNormalizesAndHandlesANSI(t *testing.T) {
	got := WrapToWidth("a\r\nb\tc", 20)
	if strings.Contains(got, "\r") || strings.Contains(got, "\t") {
		t.Fatalf("WrapToWidth should strip CR and expand tabs, got %q", got)
	}
	if got != "a\nb    c" {
		t.Fatalf("WrapToWidth normalized = %q, want %q", got, "a\nb    c")
	}

	th := DefaultTheme()
	styled := th.Accent.Render("hello world styled line")
	wrapped := WrapToWidth(styled, 10)
	for i, ln := range strings.Split(wrapped, "\n") {
		if w := ui.Width(ln); w > 10 {
			t.Errorf("wrapped ANSI line %d width = %d (>10): %q", i, w, ln)
		}
	}
}

// isValidBoundary reports whether s contains no invalid UTF-8, which would be
// the tell-tale of a cut inside a multibyte rune.
func isValidBoundary(s string) bool {
	return strings.ToValidUTF8(s, "�") == s
}

func TestBuiltinThemesResolve(t *testing.T) {
	names := ThemeNames()
	want := []string{"auto", "dark", "light", "dark-colorblind", "light-colorblind", "dark-ansi", "light-ansi"}
	if len(names) != len(want) {
		t.Fatalf("ThemeNames() = %v, want %v", names, want)
	}
	for i, name := range want {
		if names[i] != name {
			t.Errorf("ThemeNames()[%d] = %q, want %q", i, names[i], name)
		}
	}
	for _, name := range names {
		th, ok := LookupTheme(name, true)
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
	light, _ := LookupTheme("light", true)
	if light.Dark {
		t.Error("light theme should not be Dark")
	}
	dark, _ := LookupTheme("DARK", true)
	if !dark.Dark || dark.Name != "dark" {
		t.Errorf("case-insensitive dark lookup = %+v", dark)
	}
	// auto follows the terminal background.
	autoLight, _ := LookupTheme("auto", false)
	autoDark, _ := LookupTheme("auto", true)
	if autoLight.Name != "auto" || autoLight.Dark || !autoDark.Dark {
		t.Errorf("auto resolution: light=%+v dark=%+v", autoLight, autoDark)
	}
	if _, ok := LookupTheme("nope", true); ok {
		t.Error("unknown theme should not resolve")
	}
	if got := ResolveTheme("nope", true); got.Name != "auto" {
		t.Errorf("ResolveTheme(unknown) = %q, want auto", got.Name)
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

func TestSlashThemeOpensPicker(t *testing.T) {
	m := NewModel(Options{})
	m.configPath = filepath.Join(t.TempDir(), "config.toml")
	m = apply(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	next, _ := m.runSlash("/theme")
	got := next.(Model)
	if !got.picker.active {
		t.Fatalf("bare /theme should open the interactive picker")
	}
	view := stripANSI(got.View().Content)
	for _, want := range []string{
		"Theme",
		"Choose the text style that looks best with your terminal",
		"Auto (match terminal)",
		"Dark mode",
		"Light mode",
		"Dark mode (colorblind-friendly)",
		"Light mode (colorblind-friendly)",
		"Dark mode (ANSI colors only)",
		"Light mode (ANSI colors only)",
		"Syntax theme: ansi (ctrl+t to disable)",
		"function greet()",
		`"Hello, World!"`,
		`"Hello, Claude!"`,
	} {
		if !strings.Contains(view, want) {
			t.Errorf("picker view missing %q:\n%s", want, view)
		}
	}
	if _, err := os.Stat(m.configPath); !os.IsNotExist(err) {
		t.Errorf("opening picker should not write config, stat err = %v", err)
	}
}

func TestSlashThemeUnknownLeavesThemeUnchanged(t *testing.T) {
	m := NewModel(Options{})
	m.configPath = filepath.Join(t.TempDir(), "config.toml")
	next, _ := m.runSlash("/theme bogus")
	got := next.(Model)
	if got.theme.Name != "auto" {
		t.Errorf("invalid theme changed active theme to %q", got.theme.Name)
	}
	joined := strings.Join(blockTexts(got.transcript), "\n")
	if !strings.Contains(joined, `unknown theme "bogus"`) {
		t.Errorf("expected unknown-theme notice, got:\n%s", joined)
	}
	if _, err := os.Stat(m.configPath); !os.IsNotExist(err) {
		t.Errorf("invalid theme should not write config, stat err = %v", err)
	}
}

func TestSlashThemeSwitchesRepaintsAndPersists(t *testing.T) {
	m := NewModel(Options{Model: "test-model"})
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	m.configPath = cfgPath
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

func TestThemePickerNavigationLivePreviewConfirm(t *testing.T) {
	m := NewModel(Options{})
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	m.configPath = cfgPath
	m = apply(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	next, _ := m.runSlash("/theme")
	m = next.(Model)
	if m.theme.Name != "auto" {
		t.Fatalf("initial theme = %q, want auto", m.theme.Name)
	}

	// Down from Auto selects Dark mode and live-previews it.
	m = apply(t, m, keyPress("down"))
	if m.picker.currentID() != "dark" || m.theme.Name != "dark" {
		t.Fatalf("after down: picker=%q theme=%q, want dark", m.picker.currentID(), m.theme.Name)
	}
	// Down again selects Light mode and live-previews the light palette.
	m = apply(t, m, keyPress("down"))
	if m.picker.currentID() != "light" || m.theme.Name != "light" || m.theme.Dark {
		t.Fatalf("after second down: picker=%q theme=%+v, want light", m.picker.currentID(), m.theme)
	}
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Errorf("navigation must not persist config, stat err = %v", err)
	}
	// Enter confirms and persists the highlighted theme.
	next, _ = m.Update(keyPress("enter"))
	m = next.(Model)
	if m.picker.active {
		t.Error("picker should close after Enter")
	}
	if m.theme.Name != "light" {
		t.Errorf("confirmed theme = %q, want light", m.theme.Name)
	}
	cfg, err := config.LoadFileConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadFileConfig: %v", err)
	}
	if cfg.Theme != "light" {
		t.Errorf("persisted theme = %q, want light", cfg.Theme)
	}
}

func TestThemePickerEscRevertsAndDoesNotPersist(t *testing.T) {
	m := NewModel(Options{Theme: "dark"})
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	m.configPath = cfgPath
	m = apply(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	next, _ := m.runSlash("/theme")
	m = next.(Model)
	m = apply(t, m, keyPress("down"))
	if m.theme.Name != "light" {
		t.Fatalf("after down theme = %q, want light preview", m.theme.Name)
	}
	next, _ = m.Update(keyPress("esc"))
	m = next.(Model)
	if m.picker.active {
		t.Error("picker should close after Esc")
	}
	if m.theme.Name != "dark" {
		t.Errorf("Esc should restore original theme dark, got %q", m.theme.Name)
	}
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Errorf("Esc must not persist config, stat err = %v", err)
	}
}

func TestThemePickerCtrlTTogglesSyntaxPreview(t *testing.T) {
	m := apply(t, NewModel(Options{}), tea.WindowSizeMsg{Width: 100, Height: 30})
	next, _ := m.runSlash("/theme")
	m = next.(Model)
	if view := stripANSI(m.renderContent()); !strings.Contains(view, "Syntax theme: ansi (ctrl+t to disable)") {
		t.Errorf("initial footer missing ansi state:\n%s", view)
	}
	m = apply(t, m, keyPress("ctrl+t"))
	if got := m.picker.syntax; got {
		t.Error("ctrl+t should toggle syntax preview off")
	}
	if view := stripANSI(m.renderContent()); !strings.Contains(view, "Syntax theme: plain (ctrl+t to enable)") {
		t.Errorf("toggled footer missing plain state:\n%s", view)
	}
}
