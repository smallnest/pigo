package tui

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/cli/config"
	"github.com/smallnest/pigo/internal/cli/ui"
	"github.com/smallnest/pigo/internal/provider"
	"github.com/smallnest/pigo/internal/swarm"
)

func newTestSwarmManagerForTUI(t *testing.T) *swarm.Manager {
	t.Helper()
	resolver := swarm.NewLLMResolver(func() swarm.ParentLLM {
		return swarm.ParentLLM{Model: "claude-opus-4-8", ProviderName: "anthropic"}
	}, config.FileConfig{
		Swarm: config.SwarmConfig{Models: map[string]string{"fast": "deepseek-chat"}},
	}, func(string) string { return "" })
	resolver.SetStreamOverrideForTest(func(r swarm.ResolvedLLM) provider.StreamFn {
		return func(_ context.Context, model string, _ provider.LlmContext, _ provider.StreamConfig) (*provider.AssistantMessageEventStream, error) {
			s := provider.NewAssistantMessageEventStream(3)
			go func() {
				defer s.Close()
				msg := agentcore.AssistantMessage{
					RoleField:  agentcore.RoleAssistant,
					Model:      model,
					Content:    agentcore.ContentList{agentcore.NewTextContent("worker output line 1\nworker output line 2")},
					StopReason: agentcore.StopReasonEndTurn,
				}
				s.TryEmit(provider.StreamStartEvent{Partial: msg})
				s.TryEmit(provider.StreamDoneEvent{Message: msg})
			}()
			return s, nil
		}
	})
	mgr := swarm.NewManager(swarm.ManagerConfig{RepoRoot: t.TempDir(), Resolver: resolver})
	t.Cleanup(mgr.Close)
	return mgr
}

func keyPressText(r rune) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: r, Text: string(r)}
}

func keyPressCode(code rune) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: code}
}

func TestSwarmBoardModalLifecycleAndTabs(t *testing.T) {
	mgr := newTestSwarmManagerForTUI(t)
	mgr.SetTitle("Auth Refactor")
	if _, err := mgr.Add(context.Background(), "c1", swarm.AddRequest{
		Name:  "coder",
		Brief: "refactor auth middleware",
		Model: "deepseek-chat",
	}); err != nil {
		t.Fatalf("mgr.Add: %v", err)
	}
	mgr.PostBoard("reviewer", "coder", "note", "please double-check token expiry")

	m := NewModel(Options{
		Model:        "claude-opus-4-8",
		ProviderName: "anthropic",
		Tools:        []agentcore.AgentTool{mgr.Tool()},
	})
	m.width = 100
	m.height = 28

	// Bare /swarm board opens modal and schedules tick.
	next, cmd := m.runSlash("/swarm board")
	m = next.(Model)
	if !m.swarmBoard.active {
		t.Fatal("expected bare /swarm board to open swarmBoard modal")
	}
	if cmd == nil {
		t.Fatal("expected live refresh tick command when opening swarmBoard")
	}

	// Board tab renders entries, newest first, within width.
	view := m.renderSwarmBoardContent()
	if !strings.Contains(view, "Auth Refactor") || !strings.Contains(view, "token expiry") {
		t.Fatalf("Board tab missing expected content:\n%s", view)
	}
	for _, line := range strings.Split(view, "\n") {
		if w := ui.Width(line); w > m.width {
			t.Errorf("line exceeded width %d (%d): %q", m.width, w, line)
		}
	}

	// Enter expands the selected board entry.
	next, _ = m.handleSwarmBoardKey(keyPressCode(tea.KeyEnter))
	m = next.(Model)
	if !m.swarmBoard.expanded {
		t.Fatal("expected Enter to expand selected board entry")
	}

	// Filter with '/'.
	next, _ = m.handleSwarmBoardKey(keyPressText('/'))
	m = next.(Model)
	for _, r := range "expiry" {
		next, _ = m.handleSwarmBoardKey(keyPressText(r))
		m = next.(Model)
	}
	next, _ = m.handleSwarmBoardKey(keyPressCode(tea.KeyEnter))
	m = next.(Model)
	if len(m.swarmBoard.entries) != 1 || !strings.Contains(m.swarmBoard.entries[0].Content, "expiry") {
		t.Fatalf("expected 1 filtered entry, got %+v", m.swarmBoard.entries)
	}

	// Clear filter with Esc (stays open).
	next, _ = m.handleSwarmBoardKey(keyPressCode(tea.KeyEscape))
	m = next.(Model)
	if !m.swarmBoard.active || m.swarmBoard.query != "" {
		t.Fatalf("expected first Esc to clear query while staying open: active=%v query=%q", m.swarmBoard.active, m.swarmBoard.query)
	}

	// Post a message interactively with 'p'.
	next, _ = m.handleSwarmBoardKey(keyPressText('p'))
	m = next.(Model)
	for _, r := range "@coder hello k world" {
		next, _ = m.handleSwarmBoardKey(keyPressText(r))
		m = next.(Model)
	}
	next, _ = m.handleSwarmBoardKey(keyPressCode(tea.KeyEnter))
	m = next.(Model)
	if !strings.Contains(m.swarmBoard.notice, "posted #") || m.swarmBoard.entries[0].To != "coder" || !strings.Contains(m.swarmBoard.entries[0].Content, "hello k world") {
		t.Fatalf("interactive post failed: notice=%q top=%+v", m.swarmBoard.notice, m.swarmBoard.entries[0])
	}

	// Switch to Workers tab and kill selected worker asynchronously with 'k'.
	next, _ = m.handleSwarmBoardKey(keyPressCode(tea.KeyRight))
	m = next.(Model)
	if m.swarmBoard.tab != swarmBoardTabWorkers {
		t.Fatalf("expected Workers tab, got %d", m.swarmBoard.tab)
	}
	workersView := m.renderSwarmBoardContent()
	if !strings.Contains(workersView, "coder") || !strings.Contains(workersView, "deepseek-chat") {
		t.Fatalf("Workers tab missing worker info:\n%s", workersView)
	}
	next, killCmd := m.handleSwarmBoardKey(keyPressText('k'))
	m = next.(Model)
	if killCmd == nil {
		t.Fatal("expected async kill Cmd from 'k'")
	}
	doneMsg := killCmd()
	next, _ = m.Update(doneMsg)
	m = next.(Model)
	if m.swarmBoard.workers[0].State != swarm.WorkerKilled {
		t.Fatalf("expected worker state killed, got %s", m.swarmBoard.workers[0].State)
	}

	// Switch to Models tab.
	next, _ = m.handleSwarmBoardKey(keyPressCode(tea.KeyRight))
	m = next.(Model)
	modelsView := m.renderSwarmBoardContent()
	if !strings.Contains(modelsView, "claude-opus-4-8") || !strings.Contains(modelsView, "alias: fast") {
		t.Fatalf("Models tab missing expected info:\n%s", modelsView)
	}

	// Clear board with 'c'.
	next, _ = m.handleSwarmBoardKey(keyPressText('c'))
	m = next.(Model)
	if len(mgr.Board(0)) != 0 {
		t.Fatalf("expected board to be cleared, got %d entries", len(mgr.Board(0)))
	}

	// Esc closes the modal and stops rescheduling ticks.
	next, _ = m.handleSwarmBoardKey(keyPressCode(tea.KeyEscape))
	m = next.(Model)
	if m.swarmBoard.active {
		t.Fatal("expected Esc to close swarmBoard modal")
	}
	_, tickCmd := m.Update(swarmBoardTickMsg{seq: m.swarmBoard.seq})
	if tickCmd != nil {
		t.Fatal("expected no tick reschedule after modal is closed")
	}
}

func TestSwarmBoardRefreshPreservesSelectionPasteAndStaleTick(t *testing.T) {
	mgr := newTestSwarmManagerForTUI(t)
	e1 := mgr.PostBoard("a", "all", "note", "first")
	mgr.PostBoard("b", "all", "note", "second")

	m := NewModel(Options{
		Model:        "claude-opus-4-8",
		ProviderName: "anthropic",
		Tools:        []agentcore.AgentTool{mgr.Tool()},
	})
	m.width = 80
	m.height = 14
	next, _ := m.runSlash("/swarm board")
	m = next.(Model)

	// Stale tick seq must be ignored.
	_, staleCmd := m.Update(swarmBoardTickMsg{seq: m.swarmBoard.seq - 1})
	if staleCmd != nil {
		t.Fatal("expected stale tick seq to be ignored")
	}

	// Select e1 (index 1 because newest-first). Adding a newer entry must keep
	// selection pinned to e1's Seq.
	m.swarmBoard.selected = 1
	if m.swarmBoard.entries[m.swarmBoard.selected].Seq != e1.Seq {
		t.Fatalf("expected initial selection on seq %d, got %d", e1.Seq, m.swarmBoard.entries[m.swarmBoard.selected].Seq)
	}
	mgr.PostBoard("c", "all", "note", "third")
	m.swarmBoard.refresh()
	if got := m.swarmBoard.entries[m.swarmBoard.selected].Seq; got != e1.Seq {
		t.Fatalf("expected selection pinned to seq %d after refresh, got %d", e1.Seq, got)
	}

	// PasteMsg while posting appends to postDraft instead of main input.
	next, _ = m.handleSwarmBoardKey(keyPressText('p'))
	m = next.(Model)
	next, _ = m.Update(tea.PasteMsg{Content: "pasted\nline"})
	m = next.(Model)
	if m.swarmBoard.postDraft != "pasted line" {
		t.Fatalf("expected paste in postDraft, got %q", m.swarmBoard.postDraft)
	}
	if m.input.Value() != "" {
		t.Fatalf("paste leaked to main input: %q", m.input.Value())
	}

	// Models tab is scrollable and respects terminal width.
	m.swarmBoard.posting = false
	m.swarmBoard.tab = swarmBoardTabModels
	m.swarmBoard.refreshCatalog()
	if m.swarmBoard.listLen() == 0 {
		t.Fatal("expected Models tab listLen > 0")
	}
	view := m.renderSwarmBoardContent()
	for _, line := range strings.Split(view, "\n") {
		if w := ui.Width(line); w > m.width {
			t.Errorf("Models tab line exceeded width %d (%d): %q", m.width, w, line)
		}
	}
}

func TestSwarmBoardSubcommandFallsThroughInTUI(t *testing.T) {
	mgr := newTestSwarmManagerForTUI(t)
	m := NewModel(Options{
		Model:        "claude-opus-4-8",
		ProviderName: "anthropic",
		Tools:        []agentcore.AgentTool{mgr.Tool()},
	})
	next, _ := m.runSlash("/swarm board post @coder direct note")
	m = next.(Model)
	if m.swarmBoard.active {
		t.Fatal("expected /swarm board post NOT to open modal")
	}
	entries := mgr.Board(0)
	if len(entries) != 1 || entries[0].To != "coder" || entries[0].Content != "direct note" {
		t.Fatalf("expected posted entry from slash fallthrough, got %+v", entries)
	}
}
