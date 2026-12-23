package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/cli/config"
)

func TestSlashConfigOpensPicker(t *testing.T) {
	m := NewModel(Options{})
	m.configPath = filepath.Join(t.TempDir(), "config.toml")
	m = apply(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	next, _ := m.runSlash("/config")
	got := next.(Model)
	if !got.configPicker.active {
		t.Fatal("bare /config should open the interactive config picker")
	}
	view := stripANSI(got.View().Content)
	for _, want := range []string{
		"Settings", "Status", "Config", "Usage", "Stats",
		"Search settings…",
		"Auto recap",
		"Show thinking",
		"Show tool calls",
		"Predict next prompt",
		"Disable built-in tools",
		"Persistent memory",
		"on", "off",
		"↑/↓ to navigate",
		"space to toggle",
		"/ to search",
		"esc to close",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("config picker missing %q:\n%s", want, view)
		}
	}
	if _, err := os.Stat(m.configPath); !os.IsNotExist(err) {
		t.Errorf("opening config picker should not create config, stat err = %v", err)
	}
}

func TestConfigPickerTogglePersistsAndAppliesLive(t *testing.T) {
	m := NewModel(Options{AutoRecap: true})
	m.configPath = filepath.Join(t.TempDir(), "config.toml")
	m = apply(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	next, _ := m.runSlash("/config")
	m = next.(Model)
	if !m.configPicker.entries[0].value {
		t.Fatal("recap.enabled should start true")
	}

	// Space toggles the highlighted (first) setting and saves immediately.
	m = apply(t, m, keyPress("space"))
	if m.configPicker.entries[0].value {
		t.Error("space should have toggled recap.enabled to false")
	}
	if m.recap.enabled || m.opts.AutoRecap {
		t.Error("recap.enabled toggle should apply live to the model")
	}
	cfg, err := config.LoadFileConfig(m.configPath)
	if err != nil {
		t.Fatalf("LoadFileConfig: %v", err)
	}
	if cfg.Recap.IsEnabled() {
		t.Error("recap.enabled=false was not persisted")
	}
	data, _ := os.ReadFile(m.configPath)
	if !strings.Contains(string(data), "[recap]") || !strings.Contains(string(data), "enabled = false") {
		t.Errorf("saved config = %q", data)
	}

	// Down moves to show_thinking; Enter toggles it off and persists it.
	m = apply(t, m, keyPress("down"))
	if m.configPicker.selected != 1 {
		t.Fatalf("selected = %d, want 1", m.configPicker.selected)
	}
	m = apply(t, m, keyPress("enter"))
	cfg, err = config.LoadFileConfig(m.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.IsShowThinking() {
		t.Error("show_thinking should be persisted as false")
	}
	if m.transcript.showThinking {
		t.Error("show_thinking toggle should apply live to the transcript")
	}

	// Esc closes the modal without reverting persisted toggles.
	m = apply(t, m, keyPress("esc"))
	if m.configPicker.active {
		t.Error("config picker should close on Esc")
	}
}

func TestSlashConfigDirectSetListAndToggle(t *testing.T) {
	m := NewModel(Options{})
	m.configPath = filepath.Join(t.TempDir(), "config.toml")

	next, _ := m.runSlash("/config no_tools on")
	m = next.(Model)
	cfg, err := config.LoadFileConfig(m.configPath)
	if err != nil {
		t.Fatalf("LoadFileConfig: %v", err)
	}
	if !cfg.NoTools {
		t.Error("/config no_tools on did not persist")
	}
	if joined := strings.Join(blockTexts(m.transcript), "\n"); !strings.Contains(joined, "no_tools = true") {
		t.Errorf("missing direct-set confirmation:\n%s", joined)
	}

	// Bare key toggles from the current persisted value.
	next, _ = m.runSlash("/config memory.cc_index")
	m = next.(Model)
	cfg, err = config.LoadFileConfig(m.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Memory.CCIndex {
		t.Error("/config memory.cc_index toggle did not persist true")
	}

	// Explicit off works with true/false/on/off synonyms.
	next, _ = m.runSlash("/config memory.cc_index off")
	m = next.(Model)
	cfg, _ = config.LoadFileConfig(m.configPath)
	if cfg.Memory.CCIndex {
		t.Error("/config memory.cc_index off did not persist false")
	}

	next, _ = m.runSlash("/config list")
	m = next.(Model)
	joined := strings.Join(blockTexts(m.transcript), "\n")
	if !strings.Contains(joined, "no_tools") || !strings.Contains(joined, "= true") {
		t.Errorf("/config list missing setting state:\n%s", joined)
	}

	before, _ := os.ReadFile(m.configPath)
	next, _ = m.runSlash("/config not_a_key on")
	m = next.(Model)
	joined = strings.Join(blockTexts(m.transcript), "\n")
	if !strings.Contains(joined, `unknown config key "not_a_key"`) {
		t.Errorf("expected unknown key error:\n%s", joined)
	}
	after, _ := os.ReadFile(m.configPath)
	if string(after) != string(before) {
		t.Error("invalid key should not modify config")
	}
}

func TestConfigShowThinkingTogglesTranscriptVisibility(t *testing.T) {
	m := NewModel(Options{})
	m.configPath = filepath.Join(t.TempDir(), "config.toml")
	m = apply(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	m.transcript.addThought("secret reasoning line")
	m.transcript.startActivity()
	m.transcript.addToolCard(&toolCard{name: "bash", input: map[string]any{"command": "echo hi"}, response: []respNode{{text: "hi"}}, state: cardSuccess})
	m.transcript.finalizeActivity(2*time.Second, "activity secret thought")
	m.transcript.finalizeTurn(agentcore.AssistantMessage{})

	before := stripANSI(m.transcript.renderAll())
	if !strings.Contains(before, "secret reasoning line") || !strings.Contains(before, "activity secret thought") || !strings.Contains(before, "Thought for 2s") {
		t.Fatalf("thinking should be visible by default:\n%s", before)
	}

	next, _ := m.runSlash("/config show_thinking off")
	m = next.(Model)
	after := stripANSI(m.transcript.renderAll())
	for _, hidden := range []string{"secret reasoning line", "activity secret thought", "Thought for"} {
		if strings.Contains(after, hidden) {
			t.Errorf("show_thinking=false should hide %q:\n%s", hidden, after)
		}
	}
	if !strings.Contains(after, "bash(echo hi)") {
		t.Errorf("tool card should remain visible when thinking is hidden:\n%s", after)
	}
	cfg, err := config.LoadFileConfig(m.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.IsShowThinking() {
		t.Error("show_thinking=false was not persisted")
	}

	next, _ = m.runSlash("/config show_thinking on")
	m = next.(Model)
	again := stripANSI(m.transcript.renderAll())
	if !strings.Contains(again, "secret reasoning line") || !strings.Contains(again, "activity secret thought") {
		t.Errorf("show_thinking=true should show thinking again:\n%s", again)
	}
}

func TestConfigPickerTabsSearchAndScroll(t *testing.T) {
	m := NewModel(Options{})
	m.configPath = filepath.Join(t.TempDir(), "config.toml")
	m = apply(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	next, _ := m.runSlash("/config")
	m = next.(Model)
	if m.configPicker.tab != configTabConfig {
		t.Fatalf("default tab = %d, want Config", m.configPicker.tab)
	}

	// Right/left switch tabs and show each tab's content.
	m = apply(t, m, keyPress("right"))
	if m.configPicker.tab != configTabUsage {
		t.Fatalf("after right tab = %d, want Usage", m.configPicker.tab)
	}
	if view := stripANSI(m.renderContent()); !strings.Contains(view, "Context window") {
		t.Errorf("Usage tab missing context info:\n%s", view)
	}
	m = apply(t, m, keyPress("left"))
	if m.configPicker.tab != configTabConfig {
		t.Fatalf("after left tab = %d, want Config", m.configPicker.tab)
	}

	// '/' focuses search; typing filters the list.
	m = apply(t, m, keyPress("/"))
	if !m.configPicker.searching {
		t.Fatal("/ should focus the settings search")
	}
	for _, r := range "thinking" {
		m = apply(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	filtered := stripANSI(m.renderContent())
	if !strings.Contains(filtered, "Show thinking") || strings.Contains(filtered, "Auto recap") {
		t.Errorf("search filtering wrong:\n%s", filtered)
	}
	if m.configPicker.selected != 1 {
		t.Fatalf("filtered selection = %d, want show_thinking index 1", m.configPicker.selected)
	}
	// Enter leaves search mode keeping the filter; space toggles the result.
	m = apply(t, m, keyPress("enter"))
	if m.configPicker.searching {
		t.Error("enter should leave search input mode")
	}
	m = apply(t, m, keyPress("space"))
	cfg, err := config.LoadFileConfig(m.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.IsShowThinking() {
		t.Error("toggling filtered Show thinking did not persist false")
	}
	// Esc clears the query first, then closes on the next press.
	m = apply(t, m, keyPress("esc"))
	if m.configPicker.query != "" || !m.configPicker.active {
		t.Errorf("first esc should clear search query; active=%v query=%q", m.configPicker.active, m.configPicker.query)
	}
	m = apply(t, m, keyPress("esc"))
	if m.configPicker.active {
		t.Error("second esc should close the picker")
	}

	// Small height shows the "N more" scroll indicators.
	small := NewModel(Options{})
	small.configPath = filepath.Join(t.TempDir(), "config.toml")
	small = apply(t, small, tea.WindowSizeMsg{Width: 80, Height: 12})
	next, _ = small.runSlash("/config")
	small = next.(Model)
	view := stripANSI(small.renderContent())
	if !strings.Contains(view, "↓ ") || !strings.Contains(view, " more") {
		t.Errorf("small config picker should show more-below indicator:\n%s", view)
	}
}

func TestConfigShowToolCallsTogglesTranscriptVisibility(t *testing.T) {
	m := NewModel(Options{})
	m.configPath = filepath.Join(t.TempDir(), "config.toml")
	m = apply(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	m.transcript.addThought("visible thought")
	m.transcript.startActivity()
	m.transcript.addToolCard(&toolCard{name: "bash", input: map[string]any{"command": "echo hi"}, response: []respNode{{text: "hi"}}, state: cardSuccess})
	m.transcript.finalizeActivity(2*time.Second, "activity thought")
	m.transcript.finalizeTurn(agentcore.AssistantMessage{})
	m.transcript.addToolCard(&toolCard{name: "read", input: map[string]any{"path": "file.go"}, state: cardSuccess})

	before := stripANSI(m.transcript.renderAll())
	for _, want := range []string{"bash(echo hi)", "ran 1 shell command", "read", "visible thought", "activity thought"} {
		if !strings.Contains(before, want) {
			t.Fatalf("tool/thinking info should be visible by default, missing %q:\n%s", want, before)
		}
	}

	next, _ := m.runSlash("/config show_tool_calls off")
	m = next.(Model)
	after := stripANSI(m.transcript.renderAll())
	for _, hidden := range []string{"bash(echo hi)", "ran 1 shell command", "file.go"} {
		if strings.Contains(after, hidden) {
			t.Errorf("show_tool_calls=false should hide %q:\n%s", hidden, after)
		}
	}
	for _, kept := range []string{"visible thought", "activity thought", "Thought for 2s"} {
		if !strings.Contains(after, kept) {
			t.Errorf("show_tool_calls=false should keep thinking %q:\n%s", kept, after)
		}
	}
	if !m.opts.HideToolCalls || m.transcript.showTools {
		t.Errorf("live toggle did not update tool visibility: opts=%v transcript=%v", m.opts.HideToolCalls, m.transcript.showTools)
	}
	cfg, err := config.LoadFileConfig(m.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.IsShowToolCalls() {
		t.Error("show_tool_calls=false was not persisted")
	}

	next, _ = m.runSlash("/config show_tool_calls on")
	m = next.(Model)
	again := stripANSI(m.transcript.renderAll())
	if !strings.Contains(again, "bash(echo hi)") || !strings.Contains(again, "ran 1 shell command") {
		t.Errorf("show_tool_calls=true should show tools again:\n%s", again)
	}
}

func TestConfigEnableSpeculateAndReviewAutoEnablesWorktree(t *testing.T) {
	// 1. Direct command /config speculate.enabled on promotes workspace.mode to worktree.
	m := NewModel(Options{})
	m.configPath = filepath.Join(t.TempDir(), "config.toml")
	next, _ := m.runSlash("/config speculate.enabled on")
	m = next.(Model)
	cfg, err := config.LoadFileConfig(m.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Speculate.IsEnabled() || cfg.Workspace.Mode != config.WorkspaceModeWorktree {
		t.Fatalf("expected speculate=true and workspace.mode=worktree, got %+v / %+v", cfg.Speculate, cfg.Workspace)
	}
	if joined := strings.Join(blockTexts(m.transcript), "\n"); !strings.Contains(joined, `workspace.mode = "worktree"`) {
		t.Fatalf("expected auto-worktree notice in transcript:\n%s", joined)
	}

	// 2. Direct command /config review.enabled on also promotes direct -> worktree.
	m2 := NewModel(Options{})
	m2.configPath = filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(m2.configPath, []byte("[workspace]\nmode = \"direct\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	next, _ = m2.runSlash("/config review.enabled on")
	m2 = next.(Model)
	cfg2, err := config.LoadFileConfig(m2.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg2.Review.IsEnabled() || cfg2.Workspace.Mode != config.WorkspaceModeWorktree {
		t.Fatalf("expected review=true and workspace.mode=worktree, got %+v / %+v", cfg2.Review, cfg2.Workspace)
	}

	// 3. Disabling leaves workspace.mode untouched.
	next, _ = m2.runSlash("/config review.enabled off")
	m2 = next.(Model)
	cfg3, err := config.LoadFileConfig(m2.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg3.Review.IsEnabled() || cfg3.Workspace.Mode != config.WorkspaceModeWorktree {
		t.Fatalf("disabling review should keep workspace.mode=worktree, got %+v / %+v", cfg3.Review, cfg3.Workspace)
	}

	// 4. Interactive picker toggle also auto-enables worktree.
	m3 := NewModel(Options{})
	m3.configPath = filepath.Join(t.TempDir(), "config.toml")
	m3 = apply(t, m3, tea.WindowSizeMsg{Width: 100, Height: 30})
	next, _ = m3.runSlash("/config")
	m3 = next.(Model)
	for i, e := range m3.configPicker.entries {
		if e.setting.Key == "speculate.enabled" {
			m3.configPicker.selected = i
			break
		}
	}
	m3 = apply(t, m3, keyPress("space"))
	cfg4, err := config.LoadFileConfig(m3.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg4.Speculate.IsEnabled() || cfg4.Workspace.Mode != config.WorkspaceModeWorktree {
		t.Fatalf("picker toggle should enable worktree, got %+v / %+v", cfg4.Speculate, cfg4.Workspace)
	}
}
