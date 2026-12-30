package tui

import (
	"errors"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/smallnest/pigo/internal/cli/config"
	"github.com/smallnest/pigo/internal/programstatus"
	"github.com/smallnest/pigo/internal/recap"
)

// recapState owns the automatic recap lifecycle: terminal focus, timer and
// request generations, plus a monotonic conversation version so compaction
// shrinking the message count cannot suppress future recaps.
type recapState struct {
	enabled         bool
	focused         bool
	idle            time.Duration
	timerSeq        int
	requestSeq      int
	conversationRev int
	lastAutoRev     int
}

// newRecapState builds the recap lifecycle state. A non-positive idle falls
// back to the configured default so the timer is always armed with a real
// delay.
func newRecapState(enabled bool, idle time.Duration) recapState {
	if idle <= 0 {
		idle = config.DefaultRecapIdleSeconds * time.Second
	}
	return recapState{
		enabled:     enabled,
		focused:     true,
		idle:        idle,
		lastAutoRev: -1,
	}
}

func (r recapState) timerEligible(turns int) bool {
	return r.enabled && !r.focused && turns >= recap.MinAutoTurns && r.conversationRev > r.lastAutoRev
}

// recapTimerMsg fires after the terminal has stayed unfocused long enough.
type recapTimerMsg struct {
	seq   int
	turns int
	rev   int
}

// recapDoneMsg carries the result of one isolated recap request.
type recapDoneMsg struct {
	text   string
	err    error
	auto   bool
	turns  int
	reqSeq int
}

// invalidateRecap drops any pending auto-recap timer and ignores in-flight
// results. It is called when the conversation is about to change.
func (m *Model) invalidateRecap() {
	m.recap.timerSeq++
	m.recap.requestSeq++
}

// scheduleAutoRecap arms a one-shot timer when the model is idle, unfocused,
// and has enough completed turns. Calling it again replaces the prior timer by
// advancing the generation.
func (m *Model) scheduleAutoRecap() tea.Cmd {
	if m.running || m.session == nil || m.startRecapFn == nil {
		return nil
	}
	turns := recap.TurnCount(m.session.agentCtx.Messages)
	if !m.recap.timerEligible(turns) {
		return nil
	}
	m.recap.timerSeq++
	seq := m.recap.timerSeq
	rev := m.recap.conversationRev
	return tea.Tick(m.recap.idle, func(time.Time) tea.Msg {
		return recapTimerMsg{seq: seq, turns: turns, rev: rev}
	})
}

// runRecapCommand handles manual /recap in the TUI.
func (m Model) runRecapCommand() (tea.Model, tea.Cmd) {
	m.transcript.addUser("/recap")
	m.input.Clear()
	m.menu.close()
	if m.session == nil {
		m.transcript.addSystem("(recap unavailable: no active session)")
		m.relayout()
		return m, nil
	}
	if len(m.session.agentCtx.Messages) == 0 {
		m.transcript.addSystem("recap: nothing to recap yet")
		m.relayout()
		return m, nil
	}
	m.relayout()
	return m.startRecap(recap.TurnCount(m.session.agentCtx.Messages), false)
}

// startRecap launches an isolated recap request. A manual request reports an
// OSC 7501 working state; automatic recaps stay quiet in the background.
func (m Model) startRecap(turns int, auto bool) (tea.Model, tea.Cmd) {
	if m.session == nil || m.startRecapFn == nil {
		m.transcript.addSystem("(recap unavailable: no active session)")
		m.relayout()
		return m, nil
	}
	m.recap.timerSeq++
	m.recap.requestSeq++
	cmd := m.startRecapFn(turns, auto, m.recap.requestSeq)
	if auto {
		return m, cmd
	}
	return m, tea.Batch(cmd, m.workingStatus("Recapping conversation"))
}

func (m Model) handleRecapTimer(msg recapTimerMsg) (tea.Model, tea.Cmd) {
	if msg.seq != m.recap.timerSeq || m.running || m.session == nil || m.startRecapFn == nil {
		return m, nil
	}
	turns := recap.TurnCount(m.session.agentCtx.Messages)
	if msg.turns != turns || msg.rev != m.recap.conversationRev || !m.recap.timerEligible(turns) {
		return m, nil
	}
	return m.startRecap(turns, true)
}

func (m Model) handleRecapDone(msg recapDoneMsg) (tea.Model, tea.Cmd) {
	if msg.reqSeq != m.recap.requestSeq || m.session == nil {
		return m, nil
	}
	if msg.turns != recap.TurnCount(m.session.agentCtx.Messages) {
		return m, nil
	}
	if msg.err != nil {
		if msg.auto {
			return m, nil
		}
		if errors.Is(msg.err, recap.ErrNothingToRecap) {
			m.transcript.addSystem("recap: nothing to recap yet")
			m.relayout()
			return m, m.statusCmd(programstatus.Root(programstatus.StateIdle, "Nothing to recap"))
		}
		m.transcript.addSystem("recap failed: " + msg.err.Error())
		m.relayout()
		return m, m.statusCmd(programstatus.Root(programstatus.StateError, "Recap failed"))
	}

	m.transcript.addSystem("recap: " + msg.text)
	m.relayout()
	m.recap.lastAutoRev = m.recap.conversationRev
	if msg.auto {
		return m, nil
	}
	return m, m.statusCmd(programstatus.Root(programstatus.StateDone, "Recap ready"))
}
