package tui

import (
	"errors"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/programstatus"
)

func rawFromCmd(t *testing.T, cmd tea.Cmd) string {
	t.Helper()
	if cmd == nil {
		t.Fatal("expected a command, got nil")
	}
	msg := cmd()
	raw, ok := msg.(tea.RawMsg)
	if !ok {
		t.Fatalf("command produced %T, want tea.RawMsg", msg)
	}
	s, ok := raw.Msg.(string)
	if !ok {
		t.Fatalf("RawMsg.Msg = %T, want string", raw.Msg)
	}
	return s
}

func TestStatusCmdDisabledAndEnabled(t *testing.T) {
	m := NewModel(Options{})
	m.statusEnabled = false
	if cmd := m.workingStatus("Thinking"); cmd != nil {
		t.Fatalf("disabled status produced non-nil command: %#v", cmd)
	}

	m.statusEnabled = true
	got := rawFromCmd(t, m.workingStatus("Thinking"))
	want := programstatus.Sequence(programstatus.Root(programstatus.StateWorking, "Thinking"))
	if got != want {
		t.Errorf("status sequence = %q, want %q", got, want)
	}
}

func TestToolStartReportsWorking(t *testing.T) {
	m := NewModel(Options{})
	m.statusEnabled = true
	_, cmd := m.Update(toolStartMsg{id: "call-1", name: "bash"})
	got := rawFromCmd(t, cmd)
	want := programstatus.Sequence(programstatus.Root(programstatus.StateWorking, "Running bash"))
	if got != want {
		t.Errorf("tool status = %q, want %q", got, want)
	}
}

func TestStatusSequenceMsgUsesRawOutput(t *testing.T) {
	m := NewModel(Options{})
	m.statusEnabled = true
	seq := programstatus.Sequence(programstatus.RootBlocked(programstatus.KindPermission, "Approve bash"))
	_, cmd := m.Update(statusSequenceMsg{sequence: seq})
	if got := rawFromCmd(t, cmd); got != seq {
		t.Errorf("raw status = %q, want %q", got, seq)
	}
}

func TestInterruptReportsIdle(t *testing.T) {
	m := NewModel(Options{})
	m.statusEnabled = true
	m.running = true
	interrupted := false
	m.interruptFn = func() { interrupted = true }

	_, cmd := m.Update(keyPress("ctrl+c"))
	if !interrupted {
		t.Fatal("interruptFn was not called")
	}
	got := rawFromCmd(t, cmd)
	want := programstatus.Sequence(programstatus.Root(programstatus.StateIdle, "Interrupted"))
	if got != want {
		t.Errorf("interrupt status = %q, want %q", got, want)
	}
}

func TestRunEndReportSelection(t *testing.T) {
	tests := []struct {
		name        string
		interrupted bool
		turnError   string
		err         error
		wantState   programstatus.State
	}{
		{name: "done", wantState: programstatus.StateDone},
		{name: "run error", err: errors.New("boom"), wantState: programstatus.StateError},
		{name: "turn error", turnError: "provider failed", wantState: programstatus.StateError},
		{name: "interrupted overrides error", interrupted: true, err: errors.New("canceled"), wantState: programstatus.StateIdle},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := NewModel(Options{})
			m.statusEnabled = true
			m.runInterrupted = tt.interrupted
			m.runTurnError = tt.turnError
			rep := m.runEndReport(tt.err)
			if rep.State != tt.wantState {
				t.Fatalf("state = %q, want %q", rep.State, tt.wantState)
			}
			seq := rawFromCmd(t, m.statusCmd(rep))
			if seq != programstatus.Sequence(rep) {
				t.Errorf("sequence = %q, want %q", seq, programstatus.Sequence(rep))
			}
		})
	}
}

func TestTurnEndErrorFeedsRunEndReport(t *testing.T) {
	m := NewModel(Options{})
	next, _ := m.Update(turnEndMsg{msg: agentcore.AssistantMessage{
		StopReason:   agentcore.StopReasonError,
		ErrorMessage: "bad key",
	}})
	m = next.(Model)
	if m.runTurnError != "bad key" {
		t.Fatalf("runTurnError = %q, want %q", m.runTurnError, "bad key")
	}
	if rep := m.runEndReport(nil); rep.State != programstatus.StateError {
		t.Fatalf("runEndReport state = %q, want error", rep.State)
	}
}
