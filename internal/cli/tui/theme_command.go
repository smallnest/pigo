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
// bare /theme and invalid-name errors.
func themeListMessage(current string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "theme: %s\n\navailable themes:\n", current)
	for _, info := range builtinThemeInfos {
		marker := ""
		if info.Name == current {
			marker = " (current)"
		}
		fmt.Fprintf(&b, "  %-14s %s%s\n", info.Name, info.Description, marker)
	}
	b.WriteString("\nswitch with /theme <name>")
	return b.String()
}

// runThemeCommand handles /theme [name]. With no argument it prints the
// current theme and available list; with a valid name it repaints the model and
// saves the choice to config.toml.
func (m Model) runThemeCommand(line string) (tea.Model, tea.Cmd) {
	m.transcript.addUser(line)
	m.input.Clear()
	m.menu.close()

	args := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "/theme"))
	if args == "" {
		m.transcript.addSystem(themeListMessage(m.theme.Name))
		m.relayout()
		return m, nil
	}
	th, ok := LookupTheme(args)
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
