package tui

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/smallnest/pigo/internal/cli/config"
)

func newPredictionModel(t *testing.T, enabled bool) Model {
	t.Helper()
	store := newTestStore(t)
	s, _, err := newRunSessionWithStore(store, Options{
		Model:         "predict-model",
		ProviderName:  "predict-provider",
		PredictPrompt: enabled,
	})
	if err != nil {
		t.Fatalf("newRunSessionWithStore: %v", err)
	}
	s.agentCtx.Messages = recapConversation(1)
	return NewModel(Options{PredictPrompt: enabled}).withSession(s, nil)
}

func TestPredictPromptDefaultDisabled(t *testing.T) {
	m := newPredictionModel(t, false)
	called := 0
	m.startPredictFn = func(seq int) tea.Cmd {
		called++
		return func() tea.Msg { return predictionDoneMsg{text: "should not appear", seq: seq} }
	}
	m.running = true
	m.runCh = make(chan tea.Msg)
	m.spinner.begin(time.Now(), "Thinking")
	m = apply(t, m, runEndMsg{})
	if called != 0 {
		t.Fatalf("prediction called %d times when disabled, want 0", called)
	}
	if m.input.Value() != "" {
		t.Fatalf("input = %q, want empty", m.input.Value())
	}
}

func TestPredictPromptFillsInputAfterResponseAndGuardsDraft(t *testing.T) {
	m := newPredictionModel(t, true)
	var gotSeq int
	calls := 0
	m.startPredictFn = func(seq int) tea.Cmd {
		calls++
		gotSeq = seq
		return func() tea.Msg { return predictionDoneMsg{text: "run the failing tests", seq: seq} }
	}
	m.running = true
	m.runCh = make(chan tea.Msg)
	m.spinner.begin(time.Now(), "Thinking")
	m = apply(t, m, runEndMsg{})
	if calls != 1 {
		t.Fatalf("prediction calls = %d, want 1", calls)
	}
	if gotSeq == 0 || gotSeq != m.prediction.seq {
		t.Fatalf("prediction seq = %d, model seq = %d", gotSeq, m.prediction.seq)
	}

	// A user draft must never be overwritten.
	m.input.SetValue("my own draft")
	m = apply(t, m, predictionDoneMsg{text: "predicted", seq: m.prediction.seq})
	if m.input.Value() != "my own draft" {
		t.Fatalf("draft overwritten: %q", m.input.Value())
	}

	// A stale prediction sequence is ignored.
	m.input.Clear()
	m = apply(t, m, predictionDoneMsg{text: "stale", seq: m.prediction.seq - 1})
	if m.input.Value() != "" {
		t.Fatalf("stale prediction filled input: %q", m.input.Value())
	}

	// An error or an active run does not fill the input.
	m = apply(t, m, predictionDoneMsg{text: "ignored", err: errors.New("boom"), seq: m.prediction.seq})
	if m.input.Value() != "" {
		t.Fatalf("failed prediction filled input: %q", m.input.Value())
	}
	m.running = true
	m = apply(t, m, predictionDoneMsg{text: "ignored", seq: m.prediction.seq})
	if m.input.Value() != "" {
		t.Fatalf("running model was filled: %q", m.input.Value())
	}
	m.running = false

	// A fresh sequence fills the empty input.
	m = apply(t, m, predictionDoneMsg{text: "  run the tests  ", seq: m.prediction.seq})
	if m.input.Value() != "run the tests" {
		t.Fatalf("input = %q, want predicted prompt", m.input.Value())
	}
}

func TestPredictPromptFailureDoesNotRunAndSlashInvalidates(t *testing.T) {
	m := newPredictionModel(t, true)
	called := 0
	m.startPredictFn = func(seq int) tea.Cmd {
		called++
		return nil
	}
	m.running = true
	m.runCh = make(chan tea.Msg)
	m.spinner.begin(time.Now(), "Thinking")
	m.runTurnError = "provider failed"
	m = apply(t, m, runEndMsg{})
	if called != 0 {
		t.Fatalf("failed run triggered %d predictions, want 0", called)
	}

	// Pending prediction is invalidated by running a slash command.
	m.runTurnError = ""
	m.running = true
	m.runCh = make(chan tea.Msg)
	m.spinner.begin(time.Now(), "Thinking")
	m = apply(t, m, runEndMsg{})
	if called != 1 {
		t.Fatalf("prediction calls = %d, want 1", called)
	}
	seq := m.prediction.seq
	next, _ := m.runSlash("/help")
	m = next.(Model)
	m = apply(t, m, predictionDoneMsg{text: "late", seq: seq})
	if m.input.Value() != "" {
		t.Fatalf("slash should invalidate prediction, input = %q", m.input.Value())
	}
}

func TestPredictPromptConfigTogglePersistsAndClearsPrefill(t *testing.T) {
	m := NewModel(Options{PredictPrompt: true})
	m.configPath = filepath.Join(t.TempDir(), "config.toml")
	m = apply(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	m.input.SetValue("predicted prompt")
	m.prediction.prefill = "predicted prompt"

	next, _ := m.runSlash("/config predict_prompt off")
	m = next.(Model)
	if m.prediction.enabled || m.opts.PredictPrompt {
		t.Fatal("predict_prompt off should apply live")
	}
	if m.input.Value() != "" {
		t.Fatalf("turning prediction off should clear untouched prefill, got %q", m.input.Value())
	}
	cfg, err := config.LoadFileConfig(m.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.IsPredictPrompt() {
		t.Fatal("predict_prompt=false was not persisted")
	}

	next, _ = m.runSlash("/config predict_prompt on")
	m = next.(Model)
	if !m.prediction.enabled {
		t.Fatal("predict_prompt on should apply live")
	}
	cfg, err = config.LoadFileConfig(m.configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.IsPredictPrompt() {
		t.Fatal("predict_prompt=true was not persisted")
	}
}
