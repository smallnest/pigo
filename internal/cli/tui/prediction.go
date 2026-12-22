package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
)

// predictionState owns the async next-prompt prediction lifecycle. A prediction
// is requested after a successful response completes; its result prefills the
// composer only if the user has not started typing or submitted another turn.
type predictionState struct {
	enabled bool
	seq     int
	prefill string
}

func newPredictionState(enabled bool) predictionState {
	return predictionState{enabled: enabled}
}

type predictionDoneMsg struct {
	text string
	err  error
	seq  int
}

// invalidatePrediction causes any in-flight prediction result to be ignored.
func (m *Model) invalidatePrediction() {
	m.prediction.seq++
}

// clearPrefilledPrediction removes the composer text when it is still exactly
// the untouched prefilled prediction.
func (m *Model) clearPrefilledPrediction() {
	if m.prediction.prefill != "" && m.input.Value() == m.prediction.prefill {
		m.input.Clear()
		m.menu.refresh("", m.slash)
		m.relayout()
	}
	m.prediction.prefill = ""
}

func (m *Model) schedulePromptPrediction() tea.Cmd {
	if !m.prediction.enabled || m.running || m.quitting || m.session == nil || m.startPredictFn == nil {
		return nil
	}
	if len(m.session.agentCtx.Messages) == 0 {
		return nil
	}
	m.prediction.seq++
	seq := m.prediction.seq
	return m.startPredictFn(seq)
}

func (m Model) handlePredictionDone(msg predictionDoneMsg) (tea.Model, tea.Cmd) {
	if msg.seq != m.prediction.seq || !m.prediction.enabled || msg.err != nil {
		return m, nil
	}
	text := strings.TrimSpace(msg.text)
	if text == "" || m.running || m.quitting || m.session == nil || m.input.Value() != "" {
		return m, nil
	}
	m.input.SetValue(text)
	m.prediction.prefill = text
	m.menu.refresh(m.input.Value(), m.slash)
	m.relayout()
	return m, m.input.Focus()
}
