package tui

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/cli/config"
)

type recapCall struct {
	turns  int
	auto   bool
	reqSeq int
}

func recapConversation(turns int) agentcore.MessageList {
	msgs := make(agentcore.MessageList, 0, turns*2)
	for i := 0; i < turns; i++ {
		msgs = append(msgs,
			agentcore.UserMessage{
				RoleField: agentcore.RoleUser,
				Content:   agentcore.ContentList{agentcore.NewTextContent("question")},
			},
			agentcore.AssistantMessage{
				RoleField: agentcore.RoleAssistant,
				Content:   agentcore.ContentList{agentcore.NewTextContent("answer")},
			},
		)
	}
	return msgs
}

func newRecapModel(t *testing.T, turns int, autoRecap bool) Model {
	t.Helper()
	store := newTestStore(t)
	s, _, err := newRunSessionWithStore(store, Options{
		Model:        "recap-model",
		ProviderName: "recap-provider",
	})
	if err != nil {
		t.Fatalf("newRunSessionWithStore: %v", err)
	}
	s.agentCtx.Messages = recapConversation(turns)
	return NewModel(Options{AutoRecap: autoRecap}).withSession(s, nil)
}

func TestRecapManualRunsIsolatedRequest(t *testing.T) {
	m := newRecapModel(t, 2, false)
	messagesBefore := len(m.session.agentCtx.Messages)
	if err := m.session.persist(); err != nil {
		t.Fatalf("persist baseline: %v", err)
	}
	_, entriesBefore, err := m.session.store.LoadEntries(m.session.header.ID)
	if err != nil {
		t.Fatalf("LoadEntries before recap: %v", err)
	}
	var got recapCall
	m.startRecapFn = func(turns int, auto bool, reqSeq int) tea.Cmd {
		got = recapCall{turns: turns, auto: auto, reqSeq: reqSeq}
		return func() tea.Msg {
			return recapDoneMsg{text: "working on parser tests", auto: auto, turns: turns, reqSeq: reqSeq}
		}
	}

	m = typeInto(t, m, "/recap").(Model)
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(Model)
	if cmd == nil {
		t.Fatal("/recap should start a recap command")
	}
	if got.turns != 2 || got.auto || got.reqSeq == 0 {
		t.Fatalf("recap call = %+v, want manual 2-turn request", got)
	}

	m = apply(t, m, cmd())
	joined := strings.Join(blockTexts(m.transcript), "\n")
	if !strings.Contains(joined, "recap: working on parser tests") {
		t.Fatalf("transcript missing recap output:\n%s", joined)
	}
	if len(m.session.agentCtx.Messages) != messagesBefore {
		t.Fatalf("recap changed history: %d -> %d messages", messagesBefore, len(m.session.agentCtx.Messages))
	}
	_, entriesAfter, err := m.session.store.LoadEntries(m.session.header.ID)
	if err != nil {
		t.Fatalf("LoadEntries after recap: %v", err)
	}
	if len(entriesAfter) != len(entriesBefore) {
		t.Fatalf("recap changed persisted session: %d -> %d entries", len(entriesBefore), len(entriesAfter))
	}
	if m.running {
		t.Fatal("manual recap must not leave the model in a running state")
	}
	if m.input.Value() != "" {
		t.Fatalf("input after /recap = %q, want cleared", m.input.Value())
	}
}

func TestRecapWithoutSessionUnavailable(t *testing.T) {
	m := typeCommand(t, NewModel(Options{}), "/recap")
	joined := strings.Join(blockTexts(m.transcript), "\n")
	if !strings.Contains(joined, "recap unavailable: no active session") {
		t.Fatalf("expected unavailable notice, got:\n%s", joined)
	}
}

func TestRecapGuardDoesNotMatchPrefix(t *testing.T) {
	m := newRecapModel(t, 1, true)
	called := false
	m.startRecapFn = func(int, bool, int) tea.Cmd {
		called = true
		return nil
	}
	m = typeCommand(t, m, "/recapfoo")
	if called {
		t.Fatal("/recapfoo must not run /recap")
	}
}

func TestRecapManualErrorVisible(t *testing.T) {
	m := newRecapModel(t, 1, false)
	m = apply(t, m, recapDoneMsg{
		err:    errors.New("upstream failed"),
		turns:  1,
		reqSeq: m.recap.requestSeq,
	})
	joined := strings.Join(blockTexts(m.transcript), "\n")
	if !strings.Contains(joined, "recap failed: upstream failed") {
		t.Fatalf("manual recap error should be visible, got:\n%s", joined)
	}
}

func TestRecapAutoTriggersOnBlurAndDeduplicates(t *testing.T) {
	m := newRecapModel(t, 3, true)
	var calls []recapCall
	m.startRecapFn = func(turns int, auto bool, reqSeq int) tea.Cmd {
		calls = append(calls, recapCall{turns: turns, auto: auto, reqSeq: reqSeq})
		return func() tea.Msg {
			return recapDoneMsg{text: "auto summary", auto: auto, turns: turns, reqSeq: reqSeq}
		}
	}

	next, timerCmd := m.Update(tea.BlurMsg{})
	m = next.(Model)
	if timerCmd == nil {
		t.Fatal("blur with three completed turns should arm an auto-recap timer")
	}
	if len(calls) != 0 {
		t.Fatal("blur should arm the timer, not start the request immediately")
	}

	next, doneCmd := m.Update(recapTimerMsg{seq: m.recap.timerSeq, turns: 3, rev: m.recap.conversationRev})
	m = next.(Model)
	if doneCmd == nil || len(calls) != 1 {
		t.Fatalf("timer should start one request, calls=%v cmd=%v", calls, doneCmd)
	}
	if calls[0].turns != 3 || !calls[0].auto {
		t.Fatalf("recap call = %+v, want automatic 3-turn request", calls[0])
	}
	m = apply(t, m, doneCmd())
	if joined := strings.Join(blockTexts(m.transcript), "\n"); !strings.Contains(joined, "recap: auto summary") {
		t.Fatalf("transcript missing automatic recap:\n%s", joined)
	}
	next, timerCmd = m.Update(tea.BlurMsg{})
	m = next.(Model)
	if timerCmd != nil {
		t.Fatal("same turn count must not arm a second automatic recap")
	}

	m.session.agentCtx.Messages = recapConversation(4)
	beforeSeq := m.recap.timerSeq
	m.running = true
	m = apply(t, m, runEndMsg{})
	if m.recap.timerSeq <= beforeSeq {
		t.Fatal("successful run end while blurred should arm a fresh automatic recap timer")
	}
	next, doneCmd = m.Update(recapTimerMsg{seq: m.recap.timerSeq, turns: 4, rev: m.recap.conversationRev})
	m = next.(Model)
	if doneCmd == nil || len(calls) != 2 || calls[1].turns != 4 {
		t.Fatalf("new turn should start one more recap, calls=%v", calls)
	}
}

func TestRecapAutoNeedsOneTurn(t *testing.T) {
	if _, cmd := newRecapModel(t, 0, true).Update(tea.BlurMsg{}); cmd != nil {
		t.Fatal("an empty conversation should not arm automatic recap")
	}
	if _, cmd := newRecapModel(t, 1, true).Update(tea.BlurMsg{}); cmd == nil {
		t.Fatal("one completed turn should arm automatic recap")
	}
}

func TestRecapIdleDelayConfigurable(t *testing.T) {
	if got := newRecapModel(t, 1, true).recap.idle; got != config.DefaultRecapIdleSeconds*time.Second {
		t.Fatalf("default idle = %v, want %ds", got, config.DefaultRecapIdleSeconds)
	}
	if got := newRecapState(true, 0).idle; got != config.DefaultRecapIdleSeconds*time.Second {
		t.Fatalf("non-positive idle = %v, want default", got)
	}
	if got := newRecapState(true, 5*time.Second).idle; got != 5*time.Second {
		t.Fatalf("configured idle = %v, want 5s", got)
	}
	m := NewModel(Options{AutoRecap: true, AutoRecapIdle: 15 * time.Second})
	if m.recap.idle != 15*time.Second {
		t.Fatalf("Options.AutoRecapIdle not applied, idle = %v", m.recap.idle)
	}
}

func TestRecapAutoDisabled(t *testing.T) {
	m := newRecapModel(t, 3, false)
	_, cmd := m.Update(tea.BlurMsg{})
	if cmd != nil {
		t.Fatal("[recap] disabled should suppress automatic recap timers")
	}
}

func TestRecapFocusCancelsPendingTimer(t *testing.T) {
	m := newRecapModel(t, 3, true)
	called := false
	m.startRecapFn = func(int, bool, int) tea.Cmd {
		called = true
		return nil
	}

	next, timerCmd := m.Update(tea.BlurMsg{})
	m = next.(Model)
	if timerCmd == nil {
		t.Fatal("blur should arm a timer")
	}
	staleSeq := m.recap.timerSeq
	next, _ = m.Update(tea.FocusMsg{})
	m = next.(Model)

	next, cmd := m.Update(recapTimerMsg{seq: staleSeq, turns: 3, rev: m.recap.conversationRev})
	m = next.(Model)
	if cmd != nil || called {
		t.Fatal("focus must invalidate a pending auto-recap timer")
	}
	if !m.recap.focused {
		t.Fatal("model should be marked focused after FocusMsg")
	}
}

func TestRecapStaleResultDiscarded(t *testing.T) {
	m := newRecapModel(t, 3, true)
	m.startRecapFn = func(turns int, auto bool, reqSeq int) tea.Cmd {
		return func() tea.Msg {
			return recapDoneMsg{text: "stale summary", auto: auto, turns: turns, reqSeq: reqSeq}
		}
	}

	next, timerCmd := m.Update(tea.BlurMsg{})
	m = next.(Model)
	if timerCmd == nil {
		t.Fatal("blur should arm a timer")
	}
	next, doneCmd := m.Update(recapTimerMsg{seq: m.recap.timerSeq, turns: 3, rev: m.recap.conversationRev})
	m = next.(Model)
	if doneCmd == nil {
		t.Fatal("timer should start an automatic recap")
	}
	stale := doneCmd()

	m.startRunFn = func(string) (chan tea.Msg, tea.Cmd) {
		return make(chan tea.Msg), nil
	}
	next, _ = m.startPrompt("new question")
	m = next.(Model)
	m = apply(t, m, stale)

	if joined := strings.Join(blockTexts(m.transcript), "\n"); strings.Contains(joined, "stale summary") {
		t.Fatalf("stale recap result should be discarded, got:\n%s", joined)
	}
}

func TestRecapAutoErrorSilent(t *testing.T) {
	m := newRecapModel(t, 3, true)
	m = apply(t, m, recapDoneMsg{
		auto:   true,
		err:    errors.New("background failure"),
		turns:  3,
		reqSeq: m.recap.requestSeq,
	})
	joined := strings.Join(blockTexts(m.transcript), "\n")
	if strings.Contains(joined, "background failure") || strings.Contains(joined, "recap failed") {
		t.Fatalf("automatic recap failure should stay silent, got:\n%s", joined)
	}
	if m.recap.lastAutoRev != -1 {
		t.Fatalf("failed auto recap should not mark the turn complete, lastAutoRev=%d", m.recap.lastAutoRev)
	}
}

func TestRecapRunEndSchedulesWhenBlurred(t *testing.T) {
	m := newRecapModel(t, 3, true)
	m.running = true
	next, _ := m.Update(tea.BlurMsg{})
	m = next.(Model)
	before := m.recap.timerSeq
	revBefore := m.recap.conversationRev
	m = apply(t, m, runEndMsg{})
	if m.recap.conversationRev != revBefore+1 {
		t.Fatal("successful run end should advance the conversation revision")
	}
	if m.recap.timerSeq != before+1 {
		t.Fatal("successful run end while blurred should arm automatic recap")
	}

	errored := newRecapModel(t, 3, true)
	errored.running = true
	next, _ = errored.Update(tea.BlurMsg{})
	errored = next.(Model)
	before = errored.recap.timerSeq
	revBefore = errored.recap.conversationRev
	errored = apply(t, errored, runEndMsg{err: errors.New("run failed")})
	if errored.recap.conversationRev != revBefore {
		t.Fatal("failed run should not advance the conversation revision")
	}
	if errored.recap.timerSeq != before {
		t.Fatal("failed run should not arm automatic recap")
	}
}

func TestRecapCompactionDoesNotSuppressNextAutoRecap(t *testing.T) {
	m := newRecapModel(t, 10, true)
	var calls []recapCall
	m.startRecapFn = func(turns int, auto bool, reqSeq int) tea.Cmd {
		calls = append(calls, recapCall{turns: turns, auto: auto, reqSeq: reqSeq})
		return func() tea.Msg {
			return recapDoneMsg{text: "summary", auto: auto, turns: turns, reqSeq: reqSeq}
		}
	}

	next, _ := m.Update(tea.BlurMsg{})
	m = next.(Model)
	next, doneCmd := m.Update(recapTimerMsg{seq: m.recap.timerSeq, turns: 10, rev: m.recap.conversationRev})
	m = next.(Model)
	if doneCmd == nil {
		t.Fatal("first auto recap did not start")
	}
	m = apply(t, m, doneCmd())

	// Compaction rewrites the message list so a derived turn count shrinks.
	m.session.agentCtx.Messages = recapConversation(3)
	m.running = true
	m = apply(t, m, runEndMsg{})
	next, doneCmd = m.Update(recapTimerMsg{seq: m.recap.timerSeq, turns: 3, rev: m.recap.conversationRev})
	m = next.(Model)
	if doneCmd == nil || len(calls) != 2 {
		t.Fatalf("post-compaction turn should still allow auto recap, calls=%v", calls)
	}
}

func TestRecapStaleResultDiscardedAfterRebuild(t *testing.T) {
	m := newRecapModel(t, 3, true)
	m.startRecapFn = func(turns int, auto bool, reqSeq int) tea.Cmd {
		return func() tea.Msg {
			return recapDoneMsg{text: "stale after rebuild", auto: auto, turns: turns, reqSeq: reqSeq}
		}
	}

	next, _ := m.Update(tea.BlurMsg{})
	m = next.(Model)
	next, doneCmd := m.Update(recapTimerMsg{seq: m.recap.timerSeq, turns: 3, rev: m.recap.conversationRev})
	m = next.(Model)
	if doneCmd == nil {
		t.Fatal("auto recap did not start")
	}
	stale := doneCmd()

	next, _ = m.runSlash("/rebuild")
	m = next.(Model)
	m = apply(t, m, stale)
	if joined := strings.Join(blockTexts(m.transcript), "\n"); strings.Contains(joined, "stale after rebuild") {
		t.Fatalf("recap result from before /rebuild should be discarded, got:\n%s", joined)
	}
}

func TestRecapViewReportsFocus(t *testing.T) {
	if !NewModel(Options{}).View().ReportFocus {
		t.Fatal("TUI must request terminal focus reports for auto recap")
	}
}

func TestRecapUsageOnArguments(t *testing.T) {
	m := newRecapModel(t, 2, false)
	called := false
	m.startRecapFn = func(int, bool, int) tea.Cmd {
		called = true
		return nil
	}
	m = typeCommand(t, m, "/recap now please")
	if called {
		t.Fatal("/recap with arguments must not start a request")
	}
	joined := strings.Join(blockTexts(m.transcript), "\n")
	if !strings.Contains(joined, "usage: /recap") {
		t.Fatalf("/recap with arguments should print a usage note, got:\n%s", joined)
	}
}

func TestRecapManualStaleResultNotices(t *testing.T) {
	m := newRecapModel(t, 3, false)
	m.startRecapFn = func(turns int, auto bool, reqSeq int) tea.Cmd {
		return func() tea.Msg {
			return recapDoneMsg{text: "stale manual summary", auto: auto, turns: turns, reqSeq: reqSeq}
		}
	}

	m = typeInto(t, m, "/recap").(Model)
	next, doneCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(Model)
	if doneCmd == nil {
		t.Fatal("/recap should start a recap command")
	}
	stale := doneCmd()

	// The conversation moves on while the manual recap was in flight.
	m.session.agentCtx.Messages = recapConversation(4)
	m = apply(t, m, stale)

	joined := strings.Join(blockTexts(m.transcript), "\n")
	if strings.Contains(joined, "stale manual summary") {
		t.Fatalf("stale manual recap must not be shown, got:\n%s", joined)
	}
	if !strings.Contains(joined, "recap discarded") {
		t.Fatalf("stale manual recap should be reported, got:\n%s", joined)
	}
}

func TestRecapManualTimeoutVisible(t *testing.T) {
	m := newRecapModel(t, 1, false)
	m = apply(t, m, recapDoneMsg{
		err:    context.DeadlineExceeded,
		turns:  1,
		reqSeq: m.recap.requestSeq,
	})
	joined := strings.Join(blockTexts(m.transcript), "\n")
	if !strings.Contains(joined, "recap timed out") {
		t.Fatalf("manual recap timeout should be reported, got:\n%s", joined)
	}
}

func TestRecapManualErrorNotDoublePrefixed(t *testing.T) {
	// recap.Generate no longer prefixes its errors, so the transcript must show
	// the caller's label exactly once.
	m := newRecapModel(t, 1, false)
	m = apply(t, m, recapDoneMsg{
		err:    errors.New("stream: boom"),
		turns:  1,
		reqSeq: m.recap.requestSeq,
	})
	joined := strings.Join(blockTexts(m.transcript), "\n")
	if !strings.Contains(joined, "recap failed: stream: boom") {
		t.Fatalf("manual recap error = %q, want single label", joined)
	}
	if strings.Contains(joined, "recap failed: recap:") {
		t.Fatalf("manual recap error is double-prefixed:\n%s", joined)
	}
}

func TestRecapAutoStaleResultStaysSilent(t *testing.T) {
	m := newRecapModel(t, 3, true)
	m = apply(t, m, recapDoneMsg{
		text:   "stale auto summary",
		auto:   true,
		turns:  4, // conversation moved on
		reqSeq: m.recap.requestSeq,
	})
	joined := strings.Join(blockTexts(m.transcript), "\n")
	if strings.Contains(joined, "stale auto summary") || strings.Contains(joined, "recap discarded") {
		t.Fatalf("stale automatic recap must stay silent, got:\n%s", joined)
	}
}
