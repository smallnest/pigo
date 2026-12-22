package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/smallnest/pigo/internal/cli/config"
)

// defaultThemeConfigPath resolves the user config file used to persist /theme.
func defaultThemeConfigPath() string {
	return config.FileConfigPath()
}

// themeListMessage renders the current theme plus the built-in choices for
// invalid-name errors and direct /theme <name> help.
func themeListMessage(current string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "theme: %s\n\navailable themes:\n", current)
	for _, opt := range builtinThemeOptions {
		marker := ""
		if opt.ID == current {
			marker = " (current)"
		}
		fmt.Fprintf(&b, "  %-18s %s%s\n", opt.ID, opt.Label, marker)
	}
	b.WriteString("\nuse /theme for the interactive picker, or /theme <name> to switch directly")
	return b.String()
}

// runThemeCommand handles /theme [name]. With no argument it opens the
// interactive theme picker; with a valid name it repaints the model and saves
// the choice to config.toml.
func (m Model) runThemeCommand(line string) (tea.Model, tea.Cmd) {
	args := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "/theme"))
	if args == "" {
		m.menu.close()
		m.input.Clear()
		m.sel = selection{}
		m.picker = newThemePicker(m.theme.Name)
		m.relayout()
		return m, nil
	}

	m.transcript.addUser(line)
	m.input.Clear()
	m.menu.close()

	th, ok := LookupTheme(args, m.terminalDark)
	if !ok {
		m.transcript.addSystem(fmt.Sprintf("unknown theme %q\n\n%s", args, themeListMessage(m.theme.Name)))
		m.relayout()
		return m, nil
	}
	m.applyTheme(th)
	notice := fmt.Sprintf("theme switched to %s", th.Name)
	if err := m.saveTheme(th.Name); err != nil {
		notice += fmt.Sprintf(" (not saved: %v)", err)
	} else if m.themeConfigPath != "" {
		notice += fmt.Sprintf(" (saved to %s)", m.themeConfigPath)
	}
	m.transcript.addSystem(notice)
	m.relayout()
	return m, nil
}

// applyTheme swaps the active palette across every themed component: the
// transcript (including cached blocks and banner), status bar, slash menu,
// spinner, sub-agent panel (rendered from m.theme), and the Markdown renderer.
func (m *Model) applyTheme(th Theme) {
	m.theme = th
	SetMarkdownDark(th.Dark)
	m.statusBar.theme = th
	m.menu.theme = th
	m.spinner.theme = th
	m.input.setTheme(th)
	m.transcript.replaceBanner(renderBanner(th, m.opts, m.cwd))
	m.transcript.setTheme(th)
	if m.width > 0 && m.height > 0 {
		m.relayout()
	}
}

func (m Model) saveTheme(name string) error {
	path := m.themeConfigPath
	if path == "" {
		path = defaultThemeConfigPath()
	}
	if path == "" {
		return fmt.Errorf("cannot resolve config.toml path")
	}
	return config.UpdateTheme(path, name)
}
