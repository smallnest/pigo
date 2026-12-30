// This file implements the TUI's session-management slash commands: /resume,
// /rename, /branch, and /clear. They share the session store and resolution
// rules with the REPL and headless drivers, and reset the TUI's per-session
// view state (transcript, tool cards, sub-agents, recap, status bar) on every
// switch so nothing bleeds across conversations.
package tui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/cli/headless"
	"github.com/smallnest/pigo/internal/session"
)

// resetSessionView rebuilds the per-session presentation state after a switch:
// a fresh transcript (banner + seeded history), empty tool cards and sub-agent
// panel, invalidated recap generations, and a status bar reflecting the restored
// model/thinking level. The terminal size is preserved through relayout.
func (m Model) resetSessionView(history []agentcore.Message) Model {
	if m.session != nil && m.session.live != nil {
		live := m.session.live
		m.opts.Model = live.Model
		m.opts.ProviderName = live.ProviderName
		m.opts.Connection = live.Connection
		m.opts.BaseURL = live.BaseURL
		m.opts.Protocol = live.Protocol
		m.opts.ThinkingLevel = live.ThinkingLevel
	}
	m.transcript = newTranscript(m.theme)
	// Keep the startup-banner pin in sync: a session switch resets the transcript
	// but must not release the wait for the terminal background probe early.
	m.transcript.bannerPinned = m.awaitingBackground
	m.transcript.addBanner(renderBanner(m.theme, m.opts, m.cwd))
	seedTranscript(&m.transcript, history)
	m.toolCards = make(map[string]*toolCard)
	m.lastToolCard = nil
	m.subagents = subagentPanel{}
	m.pendingClearScreen = true
	m.pendingPrint = nil
	m.printDeferred = false
	m.liveWasVisible = false
	m.lastFrameHeight = 0
	m.recap.timerSeq++
	m.recap.requestSeq++
	m.recap.conversationRev++
	m.recap.lastAutoRev = -1
	m.runInterrupted = false
	m.runTurnError = ""
	m.goalRunning = false
	if m.session != nil && m.session.steer != nil {
		m.session.steer.Clear()
	}
	if m.session != nil && m.session.plan != nil {
		m.session.plan.Clear()
	}
	if m.session != nil && m.session.goal != nil {
		m.session.goal.Clear()
	}
	m.spinner.setSteers(0)
	m.statusBar.SetMode("")
	m.prediction.seq++
	m.prediction.prefill = ""
	if m.live != nil {
		m.statusBar.SetModel(m.live.Model)
		m.statusBar.SetThinking(string(m.live.ThinkingLevel))
	}
	var started time.Time
	if m.session != nil {
		started = m.session.header.CreatedAt
	}
	m.statusLine.resetSessionMetrics(started, history)
	m.relayout()
	return m
}

func (m Model) runResumeCommand(line string) (tea.Model, tea.Cmd) {
	m.transcript.addUser(line)
	m.input.Clear()
	m.menu.close()
	if m.session == nil {
		m.transcript.addSystem("(resume unavailable: no active session)")
		m.relayout()
		return m, nil
	}
	args := strings.TrimSpace(strings.TrimPrefix(line, "/resume"))
	showAll := false
	if args == "--all" || strings.HasPrefix(args, "--all ") {
		showAll = true
		args = strings.TrimSpace(strings.TrimPrefix(args, "--all"))
	}
	var (
		headers []session.SessionHeader
		err     error
	)
	if showAll {
		headers, err = m.session.store.List()
	} else {
		headers, err = m.session.store.ListForProject(m.cwd)
	}
	if err != nil {
		m.transcript.addSystem(fmt.Sprintf("cannot list sessions: %v", err))
		m.relayout()
		return m, nil
	}
	if args == "" {
		if len(headers) == 0 {
			if showAll {
				m.transcript.addSystem("no sessions")
			} else {
				m.transcript.addSystem("no sessions in this project (run /resume --all to list all sessions)")
			}
		} else {
			m.transcript.addSystem("sessions (most recent first):\n" + strings.TrimRight(headless.FormatSessionList(headers, true), "\n") +
				"\nswitch with /resume <n> or /resume <id|name>")
		}
		m.relayout()
		return m, nil
	}
	if m.running {
		m.transcript.addSystem("cannot switch sessions while a run is active")
		m.relayout()
		return m, nil
	}
	if err := m.session.persist(); err != nil {
		m.transcript.addSystem("could not persist current session: " + err.Error())
		m.relayout()
		return m, nil
	}
	var target session.SessionHeader
	if n, convErr := strconv.Atoi(args); convErr == nil {
		if n < 1 || n > len(headers) {
			m.transcript.addSystem(fmt.Sprintf("invalid selection %q — run /resume to list sessions (1..%d)", args, len(headers)))
			m.relayout()
			return m, nil
		}
		target = headers[n-1]
	} else {
		target, err = headless.ResolveSessionRefInStore(m.session.store, args, m.cwd, time.Now().UTC())
		if err != nil {
			m.transcript.addSystem(fmt.Sprintf("cannot resume %q: %v", args, err))
			m.relayout()
			return m, nil
		}
	}
	res, err := m.session.store.LoadResumed(target.ID)
	if err != nil {
		m.transcript.addSystem(fmt.Sprintf("cannot load session %s: %v", target.ID, err))
		m.relayout()
		return m, nil
	}
	if err := m.session.switchResumed(res); err != nil {
		m.transcript.addSystem(fmt.Sprintf("cannot restore session %s runtime: %v", target.ID, err))
		m.relayout()
		return m, nil
	}
	m = m.resetSessionView(res.Messages)
	m.transcript.addSystem(fmt.Sprintf("resumed session %s (%d messages)", res.Header.DisplayName(), len(res.Messages)))
	m.relayout()
	return m, m.requestStatusLine()
}

func (m Model) runRenameCommand(line string) (tea.Model, tea.Cmd) {
	m.transcript.addUser(line)
	m.input.Clear()
	m.menu.close()
	if m.session == nil {
		m.transcript.addSystem("(rename unavailable: no active session)")
		m.relayout()
		return m, nil
	}
	name := strings.TrimSpace(strings.TrimPrefix(line, "/rename"))
	if name == "" {
		if m.session.header.Name == "" {
			m.transcript.addSystem(fmt.Sprintf("session %s has no name (run /rename <name>)", m.session.header.ID))
		} else {
			m.transcript.addSystem(fmt.Sprintf("session %s is named %q", m.session.header.ID, m.session.header.Name))
		}
		m.relayout()
		return m, nil
	}
	renamed, err := m.session.store.Rename(m.session.header.ID, name)
	if err != nil {
		m.transcript.addSystem("rename failed: " + err.Error())
		m.relayout()
		return m, nil
	}
	m.session.header = renamed
	m.transcript.addSystem(fmt.Sprintf("renamed session %s to %q", renamed.ID, renamed.Name))
	m.relayout()
	return m, nil
}

func (m Model) runBranchCommand(line string) (tea.Model, tea.Cmd) {
	m.transcript.addUser(line)
	m.input.Clear()
	m.menu.close()
	if m.session == nil {
		m.transcript.addSystem("(branch unavailable: no active session)")
		m.relayout()
		return m, nil
	}
	if m.running {
		m.transcript.addSystem("cannot branch while a run is active")
		m.relayout()
		return m, nil
	}
	if err := m.session.persist(); err != nil {
		m.transcript.addSystem("could not persist current session: " + err.Error())
		m.relayout()
		return m, nil
	}
	if len(m.session.agentCtx.Messages) == 0 {
		m.transcript.addSystem("nothing to branch yet — send a message first")
		m.relayout()
		return m, nil
	}
	sourceID := m.session.header.ID
	name := strings.TrimSpace(strings.TrimPrefix(line, "/branch"))
	newHeader, path, err := m.session.store.ForkWithOptions(sourceID, session.ForkOptions{
		LeafID: m.session.curLeaf,
		Name:   name,
		Now:    time.Now().UTC(),
	})
	if err != nil {
		m.transcript.addSystem("branch failed: " + err.Error())
		m.relayout()
		return m, nil
	}
	if newHeader.Name == "" {
		if derived := session.DefaultBranchName(path); derived != "" {
			if renamed, rerr := m.session.store.Rename(newHeader.ID, derived); rerr == nil {
				newHeader = renamed
			}
		}
	}
	leaf := ""
	if len(path) > 0 {
		leaf = path[len(path)-1].ID
	}
	res := session.Resumed{Header: newHeader, Entries: path, Messages: tuiMessagesFromEntries(path), LeafID: leaf}
	if err := m.session.switchResumed(res); err != nil {
		m.transcript.addSystem(fmt.Sprintf("branch created as %s but runtime restore failed: %v", newHeader.ID, err))
		m.relayout()
		return m, nil
	}
	m = m.resetSessionView(res.Messages)
	label := newHeader.ID
	if newHeader.Name != "" {
		label = newHeader.Name + " (" + newHeader.ID + ")"
	}
	m.transcript.addSystem(fmt.Sprintf("branched session %s → %s (%d messages); original unchanged", sourceID, label, len(path)))
	m.relayout()
	return m, m.requestStatusLine()
}

func (m Model) runClearCommand(line string) (tea.Model, tea.Cmd) {
	m.transcript.addUser(line)
	m.input.Clear()
	m.menu.close()
	if m.session == nil {
		m.transcript.addSystem("(clear unavailable: no active session)")
		m.relayout()
		return m, nil
	}
	if m.running {
		m.transcript.addSystem("cannot clear while a run is active")
		m.relayout()
		return m, nil
	}
	if err := m.session.persist(); err != nil {
		m.transcript.addSystem("could not persist current session: " + err.Error())
		m.relayout()
		return m, nil
	}
	arg := strings.TrimSpace(strings.TrimPrefix(line, "/clear"))
	oldID := m.session.header.ID
	newName := ""
	if arg != "" {
		if _, err := m.session.store.Rename(oldID, arg); err != nil {
			m.transcript.addSystem("cannot name previous session: " + err.Error())
			m.relayout()
			return m, nil
		}
	} else if m.session.header.Name != "" {
		newName = m.session.header.Name
		if _, err := m.session.store.Rename(oldID, ""); err != nil {
			m.transcript.addSystem("cannot move session name: " + err.Error())
			m.relayout()
			return m, nil
		}
	}
	now := time.Now().UTC()
	header := session.SessionHeader{
		ID:            session.NewID(now),
		CreatedAt:     now,
		UpdatedAt:     now,
		Name:          newName,
		Model:         m.session.live.Model,
		Provider:      m.session.live.ProviderName,
		Connection:    m.session.live.Connection,
		BaseURL:       m.session.live.BaseURL,
		Protocol:      m.session.live.Protocol,
		ThinkingLevel: string(m.session.live.ThinkingLevel),
		SystemPrompt:  m.session.agentCtx.SystemPrompt,
		Cwd:           m.session.cwd,
	}
	if err := m.session.store.Save(header, nil); err != nil {
		m.transcript.addSystem("cannot create cleared session: " + err.Error())
		m.relayout()
		return m, nil
	}
	res := session.Resumed{Header: header, LeafID: ""}
	if stored, err := m.session.store.LoadResumed(header.ID); err == nil {
		res = stored
	}
	if err := m.session.switchResumed(res); err != nil {
		m.transcript.addSystem(fmt.Sprintf("cleared session created as %s but runtime restore failed: %v", header.ID, err))
		m.relayout()
		return m, nil
	}
	m = m.resetSessionView(nil)
	m.transcript.addSystem(fmt.Sprintf("cleared: previous session %s saved; new session %s", oldID, header.ID))
	m.relayout()
	return m, m.requestStatusLine()
}

func tuiMessagesFromEntries(entries []session.Entry) agentcore.MessageList {
	msgs := make(agentcore.MessageList, len(entries))
	for i, e := range entries {
		msgs[i] = e.Message
	}
	return msgs
}
