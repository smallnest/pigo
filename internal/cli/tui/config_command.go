package tui

import (
	"fmt"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/smallnest/pigo/internal/cli/config"
	"github.com/smallnest/pigo/internal/cli/ui"
)

// boolSetting describes one boolean config.toml setting that /config can show
// and toggle.
type boolSetting struct {
	Key         string
	Label       string
	Description string
	Get         func(config.FileConfig) bool
}

func boolPtrOr(p *bool, def bool) bool {
	if p == nil {
		return def
	}
	return *p
}

var boolConfigSettings = []boolSetting{
	{
		Key:         "recap.enabled",
		Label:       "Auto recap",
		Description: "Generate a background recap when the terminal loses focus (live)",
		Get:         func(c config.FileConfig) bool { return c.Recap.IsEnabled() },
	},
	{
		Key:         "show_thinking",
		Label:       "Show thinking",
		Description: "Display model thinking/reasoning blocks in the transcript (live)",
		Get:         func(c config.FileConfig) bool { return c.IsShowThinking() },
	},
	{
		Key:         "show_tool_calls",
		Label:       "Show tool calls",
		Description: "Display tool-call cards and activity in the transcript (live)",
		Get:         func(c config.FileConfig) bool { return c.IsShowToolCalls() },
	},
	{
		Key:         "predict_prompt",
		Label:       "Predict next prompt",
		Description: "Prefill the input with a predicted prompt after each response (live)",
		Get:         func(c config.FileConfig) bool { return c.IsPredictPrompt() },
	},
	{
		Key:         "no_tools",
		Label:       "Disable built-in tools",
		Description: "Disable built-in file and shell tools (next launch)",
		Get:         func(c config.FileConfig) bool { return c.NoTools },
	},
	{
		Key:         "no_skills",
		Label:       "Disable skills",
		Description: "Do not load ~/.agents/skills as slash commands (next launch)",
		Get:         func(c config.FileConfig) bool { return c.NoSkills },
	},
	{
		Key:         "approve",
		Label:       "Auto-approve working directory",
		Description: "Trust the launch directory automatically (next launch)",
		Get:         func(c config.FileConfig) bool { return c.Approve },
	},
	{
		Key:         "memory.enabled",
		Label:       "Persistent memory",
		Description: "Enable the persistent memory store (next launch)",
		Get:         func(c config.FileConfig) bool { return boolPtrOr(c.Memory.Enabled, config.DefaultMemoryEnabled) },
	},
	{
		Key:         "memory.reconcile_on_search",
		Label:       "Reconcile memory on search",
		Description: "Lazily re-index memory before each search (next launch)",
		Get: func(c config.FileConfig) bool {
			return boolPtrOr(c.Memory.ReconcileOnSearch, config.DefaultMemoryReconcileOnSearch)
		},
	},
	{
		Key:         "memory.cc_index",
		Label:       "Index Claude Code memory",
		Description: "Also index ~/.claude memory read-only (next launch)",
		Get:         func(c config.FileConfig) bool { return c.Memory.CCIndex },
	},
	{
		Key:         "dream.enabled",
		Label:       "Auto memory consolidation",
		Description: "Run background dream consolidation every 7 days (next launch)",
		Get:         func(c config.FileConfig) bool { return boolPtrOr(c.Dream.Enabled, true) },
	},
	{
		Key:         "semantic.enabled",
		Label:       "Semantic context tools",
		Description: "Enable task-aware Go outline, inspect, blast radius, and semantic edit (next launch)",
		Get:         func(c config.FileConfig) bool { return c.Semantic.IsEnabled() },
	},
	{
		Key:         "speculate.enabled",
		Label:       "Speculative search",
		Description: "Enable manual /speculate hypothesis search; requires workspace.mode=worktree (next launch)",
		Get:         func(c config.FileConfig) bool { return c.Speculate.IsEnabled() },
	},
	{
		Key:         "review.enabled",
		Label:       "Verifiable review",
		Description: "Enable version-bound evidence collection and /review (next launch)",
		Get:         func(c config.FileConfig) bool { return c.Review.IsEnabled() },
	},
}

func lookupBoolSetting(key string) (boolSetting, bool) {
	key = strings.TrimSpace(key)
	for _, s := range boolConfigSettings {
		if strings.EqualFold(s.Key, key) {
			return s, true
		}
	}
	return boolSetting{}, false
}

func (m Model) userConfigPath() string {
	if m.configPath != "" {
		return m.configPath
	}
	return defaultConfigPath()
}

type configPickerEntry struct {
	setting boolSetting
	value   bool
}

const (
	configTabSettings = iota
	configTabStatus
	configTabConfig
	configTabUsage
	configTabStats
)

var configTabNames = []string{"Settings", "Status", "Config", "Usage", "Stats"}

type configPicker struct {
	active    bool
	tab       int
	selected  int // absolute index into entries
	path      string
	entries   []configPickerEntry
	query     string
	searching bool
	notice    string
}

func newConfigPicker(path string) configPicker {
	p := configPicker{active: true, tab: configTabConfig, path: path}
	cfg, err := config.LoadFileConfig(path)
	if err != nil {
		p.notice = "read config: " + err.Error()
	}
	for _, s := range boolConfigSettings {
		p.entries = append(p.entries, configPickerEntry{setting: s, value: s.Get(cfg)})
	}
	return p
}

func (p configPicker) filteredIndices() []int {
	q := strings.ToLower(strings.TrimSpace(p.query))
	out := make([]int, 0, len(p.entries))
	for i, e := range p.entries {
		if q == "" ||
			strings.Contains(strings.ToLower(e.setting.Label), q) ||
			strings.Contains(strings.ToLower(e.setting.Key), q) ||
			strings.Contains(strings.ToLower(e.setting.Description), q) {
			out = append(out, i)
		}
	}
	return out
}

func (m *Model) clampConfigSelection() {
	idxs := m.configPicker.filteredIndices()
	if len(idxs) == 0 {
		return
	}
	for _, idx := range idxs {
		if idx == m.configPicker.selected {
			return
		}
	}
	m.configPicker.selected = idxs[0]
}

func (m Model) handleConfigPickerKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if !m.configPicker.active {
		return m, nil
	}
	key := msg.String()
	if m.configPicker.searching {
		switch key {
		case "esc":
			m.configPicker.searching = false
			m.configPicker.query = ""
			m.clampConfigSelection()
		case "enter":
			m.configPicker.searching = false
		case "backspace", "ctrl+h":
			r := []rune(m.configPicker.query)
			if len(r) > 0 {
				m.configPicker.query = string(r[:len(r)-1])
			}
			m.clampConfigSelection()
		case "up":
			m.moveConfigPicker(-1)
		case "down":
			m.moveConfigPicker(1)
		default:
			if msg.Text != "" {
				m.configPicker.query += msg.Text
				m.clampConfigSelection()
			}
		}
		return m, nil
	}
	switch key {
	case "up":
		m.moveConfigPicker(-1)
	case "down":
		m.moveConfigPicker(1)
	case "left", "shift+tab":
		m.switchConfigTab(-1)
	case "right", "tab":
		m.switchConfigTab(1)
	case "space", "enter", " ":
		if m.configPicker.tab == configTabConfig {
			m.toggleConfigPicker()
		}
	case "/":
		m.configPicker.tab = configTabConfig
		m.configPicker.searching = true
	case "esc", "ctrl+c":
		if m.configPicker.query != "" {
			m.configPicker.query = ""
			m.configPicker.searching = false
			m.clampConfigSelection()
			return m, nil
		}
		m.configPicker.searching = false
		m.configPicker.active = false
		m.relayout()
	}
	return m, nil
}

func (m *Model) switchConfigTab(delta int) {
	n := len(configTabNames)
	if n == 0 {
		return
	}
	m.configPicker.tab = (m.configPicker.tab + delta + n) % n
	m.configPicker.searching = false
}

func (m *Model) moveConfigPicker(delta int) {
	idxs := m.configPicker.filteredIndices()
	if len(idxs) == 0 {
		return
	}
	pos := 0
	for i, idx := range idxs {
		if idx == m.configPicker.selected {
			pos = i
			break
		}
	}
	pos = (pos + delta + len(idxs)) % len(idxs)
	m.configPicker.selected = idxs[pos]
}

func (m *Model) toggleConfigPicker() {
	idxs := m.configPicker.filteredIndices()
	if len(idxs) == 0 {
		return
	}
	found := false
	for _, idx := range idxs {
		if idx == m.configPicker.selected {
			found = true
			break
		}
	}
	if !found {
		return
	}
	idx := m.configPicker.selected
	entry := &m.configPicker.entries[idx]
	next := !entry.value
	if err := config.UpdateBool(m.configPicker.path, entry.setting.Key, next); err != nil {
		m.configPicker.notice = fmt.Sprintf("save %s: %v", entry.setting.Key, err)
		return
	}
	wtChanged, wtErr := ensureWorktreeForFeature(m.configPicker.path, entry.setting.Key, next)
	if wtErr != nil {
		m.configPicker.notice = fmt.Sprintf("save workspace.mode: %v", wtErr)
		return
	}
	entry.value = next
	if wtChanged {
		m.configPicker.notice = `also set workspace.mode = "worktree"`
	} else {
		m.configPicker.notice = ""
	}
	m.applyBoolSettingLive(entry.setting.Key, next)
}

// ensureWorktreeForFeature persists workspace.mode = "worktree" whenever the
// user enables speculate.enabled or review.enabled so pigo starts cleanly on
// the next launch without manual config editing. Disabling leaves workspace.mode
// untouched.
func ensureWorktreeForFeature(path, key string, value bool) (bool, error) {
	if !value || (key != "speculate.enabled" && key != "review.enabled") {
		return false, nil
	}
	cfg, err := config.LoadFileConfig(path)
	if err != nil {
		return false, err
	}
	if strings.EqualFold(strings.TrimSpace(cfg.Workspace.Mode), config.WorkspaceModeWorktree) {
		return false, nil
	}
	if err := config.UpdateString(path, "workspace.mode", config.WorkspaceModeWorktree); err != nil {
		return false, err
	}
	return true, nil
}

func (m *Model) applyBoolSettingLive(key string, value bool) {
	switch key {
	case "recap.enabled":
		m.opts.AutoRecap = value
		m.recap.enabled = value
	case "show_thinking":
		m.opts.HideThinking = !value
		m.transcript.setShowThinking(value)
	case "show_tool_calls":
		m.opts.HideToolCalls = !value
		m.transcript.setShowTools(value)
	case "predict_prompt":
		m.opts.PredictPrompt = value
		m.prediction.enabled = value
		m.invalidatePrediction()
		if !value {
			m.clearPrefilledPrediction()
		}
	}
}

func (m Model) renderConfigPickerContent() string {
	width := m.width
	if width <= 0 {
		width = 80
	}
	height := m.height
	if height <= 0 {
		height = 24
	}
	lines := m.configPickerView(width, height)
	if len(lines) > height {
		lines = lines[:height]
	}
	for len(lines) < height {
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n")
}

type configInfoRow struct {
	label string
	value string
}

func onOff(v bool) string {
	if v {
		return "on"
	}
	return "off"
}

func (m Model) configPickerView(width, height int) []string {
	const base = "  "
	p := m.configPicker
	theme := m.theme
	subtitle := theme.ToolBody

	// Tab bar (mirrors Claude Code's Settings/Status/Config/Usage/Stats tabs).
	activeTab := lipgloss.NewStyle().Reverse(true).Bold(true)
	tabs := make([]string, 0, len(configTabNames))
	for i, name := range configTabNames {
		label := " " + name + " "
		if i == p.tab {
			tabs = append(tabs, activeTab.Render(label))
		} else {
			tabs = append(tabs, subtitle.Render(label))
		}
	}
	lines := []string{base + strings.Join(tabs, " "), ""}

	// Search input.
	if p.query == "" && !p.searching {
		lines = append(lines, base+"⌕ "+subtitle.Render("Search settings…"))
	} else {
		query := p.query
		if p.searching {
			query += "▏"
		}
		lines = append(lines, base+"⌕ "+theme.Accent.Render(query))
	}
	lines = append(lines, "")

	switch p.tab {
	case configTabSettings:
		lines = append(lines, m.configInfoLines(width, []configInfoRow{
			{"Config file", m.userConfigPath()},
			{"Theme", m.theme.Name},
			{"Model", firstNonEmpty(m.opts.Model, "—")},
			{"Provider", firstNonEmpty(m.opts.ProviderName, "—")},
			{"Protocol", firstNonEmpty(m.opts.Protocol, "—")},
			{"Thinking level", firstNonEmpty(string(m.opts.ThinkingLevel), "off")},
		})...)
	case configTabStatus:
		sessionID := "(none)"
		if m.session != nil {
			sessionID = m.session.header.ID
		}
		lines = append(lines, m.configInfoLines(width, []configInfoRow{
			{"Config file", m.userConfigPath()},
			{"Session", sessionID},
			{"Auto recap", onOff(m.recap.enabled)},
			{"Show thinking", onOff(m.transcript.showThinking)},
			{"Theme", m.theme.Name},
		})...)
	case configTabConfig:
		lines = append(lines, m.configBoolLines(width, height)...)
	case configTabUsage:
		rows := []configInfoRow{
			{"Context window", fmt.Sprintf("%d", m.opts.ContextWindow)},
		}
		if m.statusBar.contextPct >= 0 {
			rows = append(rows,
				configInfoRow{"Context usage", fmt.Sprintf("%d%%", m.statusBar.contextPct)},
				configInfoRow{"Tokens", fmt.Sprintf("%d / %d", m.statusBar.tokens, m.statusBar.window)},
			)
		} else {
			rows = append(rows, configInfoRow{"Context usage", "unknown"})
		}
		lines = append(lines, m.configInfoLines(width, rows)...)
	case configTabStats:
		rows := []configInfoRow{
			{"Transcript blocks", strconv.Itoa(len(m.transcript.blocks))},
		}
		if m.session != nil {
			rows = append(rows,
				configInfoRow{"Session id", m.session.header.ID},
				configInfoRow{"Messages", strconv.Itoa(len(m.session.agentCtx.Messages))},
			)
		} else {
			rows = append(rows, configInfoRow{"Session", "(none)"})
		}
		lines = append(lines, m.configInfoLines(width, rows)...)
	}
	if p.notice != "" {
		lines = append(lines, "", base+theme.Warn.Render(p.notice))
	}

	footer := base + subtitle.Render("←/→ tabs · ↑/↓ to navigate · space to toggle · / to search · esc to close")
	if height > 0 {
		maxContent := height - 2
		if maxContent < 0 {
			maxContent = 0
		}
		if len(lines) > maxContent {
			lines = lines[:maxContent]
		}
		for len(lines) < maxContent {
			lines = append(lines, "")
		}
		lines = append(lines, "", footer)
	} else {
		lines = append(lines, "", footer)
	}
	return lines
}

func configValueColumn(width int) int {
	col := width / 2
	if col < 28 {
		col = 28
	}
	if col > width-12 {
		col = width - 12
	}
	if col < 12 {
		col = 12
	}
	return col
}

func (m Model) configInfoLines(width int, rows []configInfoRow) []string {
	const base = "  "
	theme := m.theme
	normal := theme.Assistant
	subtitle := theme.ToolBody
	valueCol := configValueColumn(width)
	lines := make([]string, 0, len(rows))
	for _, row := range rows {
		labelText := row.label
		maxLabel := valueCol - 4
		if maxLabel < 1 {
			maxLabel = 1
		}
		if ui.Width(labelText) > maxLabel {
			labelText = TruncateToWidth(labelText, maxLabel)
		}
		used := 2 + 2 + ui.Width(labelText)
		pad := valueCol - used
		if pad < 1 {
			pad = 1
		}
		lines = append(lines, base+"  "+normal.Render(labelText)+strings.Repeat(" ", pad)+subtitle.Render(row.value))
	}
	return lines
}

func (m Model) configBoolLines(width, height int) []string {
	const base = "  "
	p := m.configPicker
	theme := m.theme
	subtitle := theme.ToolBody
	accent := theme.Accent.Bold(true)
	normal := theme.Assistant
	idxs := p.filteredIndices()
	if len(idxs) == 0 {
		return []string{base + "  " + subtitle.Render("No settings match")}
	}
	budget := height - 8
	if budget < 1 {
		budget = 1
	}
	pos := 0
	for i, idx := range idxs {
		if idx == p.selected {
			pos = i
			break
		}
	}
	start, end := 0, len(idxs)
	if len(idxs) > budget {
		start = pos - budget/2
		if start < 0 {
			start = 0
		}
		if start > len(idxs)-budget {
			start = len(idxs) - budget
		}
		end = start + budget
	}
	valueCol := configValueColumn(width)
	lines := make([]string, 0, end-start+2)
	if start > 0 {
		lines = append(lines, base+subtitle.Render(fmt.Sprintf("↑ %d more", start)))
	}
	for _, idx := range idxs[start:end] {
		entry := p.entries[idx]
		cursor := "  "
		labelStyle := normal
		if idx == p.selected {
			cursor = accent.Render("❯ ")
			labelStyle = accent
		}
		labelText := entry.setting.Label
		maxLabel := valueCol - 5
		if maxLabel < 1 {
			maxLabel = 1
		}
		if ui.Width(labelText) > maxLabel {
			labelText = TruncateToWidth(labelText, maxLabel)
		}
		used := 2 + 2 + ui.Width(labelText)
		pad := valueCol - used
		if pad < 1 {
			pad = 1
		}
		lines = append(lines, base+cursor+labelStyle.Render(labelText)+strings.Repeat(" ", pad)+subtitle.Render(onOff(entry.value)))
	}
	if end < len(idxs) {
		lines = append(lines, base+subtitle.Render(fmt.Sprintf("↓ %d more", len(idxs)-end)))
	}
	return lines
}

// runConfigCommand handles /config [key] [on|off] and /config list. Bare
// /config opens the interactive boolean-settings picker.
func (m Model) runConfigCommand(line string) (tea.Model, tea.Cmd) {
	args := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "/config"))
	if args == "" {
		m.menu.close()
		m.input.Clear()
		m.sel = selection{}
		m.configPicker = newConfigPicker(m.userConfigPath())
		m.relayout()
		return m, nil
	}

	m.transcript.addUser(line)
	m.input.Clear()
	m.menu.close()
	path := m.userConfigPath()

	fields := strings.Fields(args)
	if len(fields) == 1 && strings.EqualFold(fields[0], "list") {
		cfg, err := config.LoadFileConfig(path)
		var msg string
		if err != nil {
			msg = fmt.Sprintf("cannot read config %s: %v", path, err)
		} else {
			msg = configListMessage(cfg, path)
		}
		m.transcript.addSystem(msg)
		m.relayout()
		return m, nil
	}
	if len(fields) == 0 || len(fields) > 2 {
		m.transcript.addSystem("usage: /config [<key> [on|off]] | /config list")
		m.relayout()
		return m, nil
	}
	setting, ok := lookupBoolSetting(fields[0])
	if !ok {
		m.transcript.addSystem(fmt.Sprintf("unknown config key %q\n\n%s", fields[0], configKeysMessage()))
		m.relayout()
		return m, nil
	}
	cfg, err := config.LoadFileConfig(path)
	if err != nil {
		m.transcript.addSystem(fmt.Sprintf("cannot read config %s: %v", path, err))
		m.relayout()
		return m, nil
	}
	value := !setting.Get(cfg)
	if len(fields) == 2 {
		parsed, ok := parseConfigBool(fields[1])
		if !ok {
			m.transcript.addSystem(fmt.Sprintf("invalid boolean %q (use on|off)", fields[1]))
			m.relayout()
			return m, nil
		}
		value = parsed
	}
	if err := config.UpdateBool(path, setting.Key, value); err != nil {
		m.transcript.addSystem(fmt.Sprintf("config save failed: %v", err))
		m.relayout()
		return m, nil
	}
	wtChanged, wtErr := ensureWorktreeForFeature(path, setting.Key, value)
	if wtErr != nil {
		m.transcript.addSystem(fmt.Sprintf("config save failed (workspace.mode): %v", wtErr))
		m.relayout()
		return m, nil
	}
	m.applyBoolSettingLive(setting.Key, value)
	msg := fmt.Sprintf("%s = %t (saved to %s)", setting.Key, value, path)
	if wtChanged {
		msg += `; also set workspace.mode = "worktree"`
	}
	m.transcript.addSystem(msg)
	m.relayout()
	return m, nil
}

func parseConfigBool(s string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "on", "true", "yes", "1":
		return true, true
	case "off", "false", "no", "0":
		return false, true
	default:
		return false, false
	}
}

func configListMessage(cfg config.FileConfig, path string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "config file: %s\n", path)
	for _, s := range boolConfigSettings {
		fmt.Fprintf(&b, "  %-28s = %t\n", s.Key, s.Get(cfg))
	}
	b.WriteString("\nuse /config to open the interactive picker, or /config <key> [on|off]")
	return b.String()
}

func configKeysMessage() string {
	var b strings.Builder
	b.WriteString("available boolean keys:")
	for _, s := range boolConfigSettings {
		fmt.Fprintf(&b, "\n  %-28s %s", s.Key, s.Label)
	}
	return b.String()
}
