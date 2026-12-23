package tui

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/provider"
	"github.com/smallnest/pigo/internal/runtime"
)

func newSteerTestModel(t *testing.T) (Model, *runSession) {
	t.Helper()
	t.Setenv("PIGO_HOME", t.TempDir())
	store := newTestStore(t)
	s, _, err := newRunSessionWithStore(store, Options{Model: "steer-model", ProviderName: "steer-provider"})
	if err != nil {
		t.Fatalf("newRunSessionWithStore: %v", err)
	}
	m := NewModel(Options{Model: "steer-model", ProviderName: "steer-provider"}).withSession(s, nil)
	m = apply(t, m, tea.WindowSizeMsg{Width: 100, Height: 24})
	return m, s
}

func TestTUISteerMidRunQueueListClearAndApply(t *testing.T) {
	m, s := newSteerTestModel(t)
	interrupted := false
	m.interruptFn = func() { interrupted = true }
	m.running = true
	m.runCh = make(chan tea.Msg, 4)
	m.spinner.begin(time.Now(), "medium")

	// Typing "/steer keep tests small" and pressing Enter queues steering
	// without interrupting the active run.
	m = typeInto(t, m, "/steer keep tests small").(Model)
	m = apply(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})

	if interrupted {
		t.Fatal("mid-run /steer must not interrupt the run")
	}
	if m.input.Value() != "" {
		t.Errorf("input after /steer = %q, want cleared", m.input.Value())
	}
	if got := s.steer.Pending(); len(got) != 1 || got[0] != "keep tests small" {
		t.Fatalf("queued steering = %v, want [keep tests small]", got)
	}
	if sp := stripANSI(m.spinner.view(120)); !strings.Contains(sp, "1 steer queued") {
		t.Errorf("spinner view missing steer badge: %q", sp)
	}
	if !hasSystemBlockContaining(m.transcript, "queued steering guidance (1 pending") {
		t.Errorf("transcript missing queued steering notice: %v", blockTexts(m.transcript))
	}

	// Bare /steer lists queued directives.
	m = typeInto(t, m, "/steer").(Model)
	// Submit via enter; popup is open with /steer selected so it runs /steer.
	m = apply(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !hasSystemBlockContaining(m.transcript, "queued steering (1):") || !hasSystemBlockContaining(m.transcript, "keep tests small") {
		t.Errorf("bare /steer did not list queued item: %v", blockTexts(m.transcript))
	}

	// /steer clear drops pending items and clears the spinner badge.
	m = typeInto(t, m, "/steer clear").(Model)
	m = apply(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if s.steer.Len() != 0 {
		t.Fatalf("steer queue len after clear = %d, want 0", s.steer.Len())
	}
	if sp := stripANSI(m.spinner.view(120)); strings.Contains(sp, "steer queued") {
		t.Errorf("spinner still shows steer badge after clear: %q", sp)
	}

	// steerAppliedMsg clears badge and notes application in the transcript.
	m.spinner.setSteers(1)
	m = apply(t, m, steerAppliedMsg{count: 1})
	if sp := stripANSI(m.spinner.view(120)); strings.Contains(sp, "steer queued") {
		t.Errorf("spinner still shows steer badge after steerAppliedMsg: %q", sp)
	}
	if !hasSystemBlockContaining(m.transcript, "(steering guidance applied)") {
		t.Errorf("transcript missing steering applied note: %v", blockTexts(m.transcript))
	}

	// Leftover queued steers are cleared when the run ends.
	s.steer.Enqueue("too late")
	m.spinner.setSteers(1)
	m = apply(t, m, runEndMsg{})
	if s.steer.Len() != 0 {
		t.Fatalf("steer queue should be cleared on runEndMsg, got %d", s.steer.Len())
	}
	if !hasSystemBlockContaining(m.transcript, "cleared 1 unapplied steering") {
		t.Errorf("transcript missing unapplied clear note: %v", blockTexts(m.transcript))
	}
}

func TestTUISteerMidRunAutocompleteAndNonSteerDraft(t *testing.T) {
	m, _ := newSteerTestModel(t)
	interrupted := false
	m.interruptFn = func() { interrupted = true }
	m.running = true
	m.spinner.begin(time.Now(), "")

	// While running, "/" opens the autocomplete menu with /btw and /steer.
	m = typeInto(t, m, "/").(Model)
	if !m.menu.active {
		t.Fatal("slash menu should open while running")
	}
	names := menuNames(m)
	if len(names) != 2 || names[0] != "/btw" || names[1] != "/steer" {
		t.Fatalf("mid-run slash candidates = %v, want [/btw /steer]", names)
	}

	// Clear and type a regular prompt while running; Enter preserves draft and hints /steer.
	m.menu.close()
	m.input.SetValue("not a steer command")
	m = apply(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if interrupted {
		t.Fatal("non-/steer Enter while running must not interrupt")
	}
	if got := m.input.Value(); got != "not a steer command" {
		t.Errorf("draft was lost on non-/steer Enter: got %q", got)
	}
	if !hasSystemBlockContaining(m.transcript, "use /steer <instructions>") {
		t.Errorf("missing /steer hint in transcript: %v", blockTexts(m.transcript))
	}
}

func TestTUISteerIdleStartsRunWithFormattedPrompt(t *testing.T) {
	m, _ := newSteerTestModel(t)
	var ran string
	m.startRunFn = func(prompt string) (chan tea.Msg, tea.Cmd) {
		ran = prompt
		return make(chan tea.Msg, 1), func() tea.Msg { return nil }
	}

	// Bare /steer while idle shows usage and does not start a run.
	next, _ := m.runSlash("/steer")
	gm := next.(Model)
	if gm.running {
		t.Fatal("bare /steer while idle must not start a run")
	}
	if !hasSystemBlockContaining(gm.transcript, "usage: /steer") {
		t.Errorf("bare /steer missing usage note: %v", blockTexts(gm.transcript))
	}

	// /steer <guidance> while idle runs a turn with the amendment prompt.
	next, _ = gm.runSlash("/steer keep backwards compatibility")
	gm = next.(Model)
	if !gm.running {
		t.Fatal("/steer <guidance> while idle should start a run")
	}
	want := runtime.FormatSteeringPrompt("keep backwards compatibility")
	if ran != want {
		t.Errorf("ran prompt =\n%s\nwant:\n%s", ran, want)
	}
}

func TestTUISteerRemoteInputPreservesLocalDraft(t *testing.T) {
	m, s := newSteerTestModel(t)
	if _, err := s.startRemote(); err != nil {
		t.Fatalf("startRemote: %v", err)
	}
	defer s.stopRemote()

	m.running = true
	m.spinner.begin(time.Now(), "")
	m.input.SetValue("my local draft")

	next, _ := m.Update(remoteInputMsg{text: "/steer focus on tests"})
	gm := next.(Model)
	if got := gm.input.Value(); got != "my local draft" {
		t.Errorf("remote /steer clobbered local draft: got %q", got)
	}
	if got := s.steer.Pending(); len(got) != 1 || got[0] != "focus on tests" {
		t.Fatalf("remote /steer queued = %v, want [focus on tests]", got)
	}
}

type steerBlockingTool struct {
	started chan struct{}
	release chan struct{}
}

func (st *steerBlockingTool) Name() string        { return "wait_tool" }
func (st *steerBlockingTool) Description() string { return "blocks until released" }
func (st *steerBlockingTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object"}`)
}
func (st *steerBlockingTool) ExecutionMode() agentcore.ToolExecutionMode {
	return agentcore.ToolExecutionSequential
}
func (st *steerBlockingTool) Execute(ctx context.Context, callID string, args json.RawMessage, onUpdate agentcore.ToolUpdateFunc) (agentcore.AgentToolResult, error) {
	close(st.started)
	<-st.release
	return agentcore.AgentToolResult{Content: agentcore.ContentList{agentcore.NewTextContent("done")}}, nil
}

type steerRecordingProvider struct {
	calls int
	reqs  []provider.CompletionRequest
}

func (p *steerRecordingProvider) Name() string            { return "steer-fake" }
func (p *steerRecordingProvider) Models() []provider.Model { return []provider.Model{{Provider: "steer-fake", ID: "fake"}} }
func (p *steerRecordingProvider) StreamCompletion(ctx context.Context, req provider.CompletionRequest) (*provider.AssistantMessageEventStream, error) {
	p.calls++
	p.reqs = append(p.reqs, req)
	var final agentcore.AssistantMessage
	if p.calls == 1 {
		final = agentcore.AssistantMessage{
			RoleField:  agentcore.RoleAssistant,
			StopReason: agentcore.StopReasonToolUse,
			Content:    agentcore.ContentList{agentcore.NewToolCallContent("c1", "wait_tool", json.RawMessage(`{}`))},
		}
	} else {
		final = agentcore.AssistantMessage{
			RoleField:  agentcore.RoleAssistant,
			StopReason: agentcore.StopReasonEndTurn,
			Content:    agentcore.ContentList{agentcore.NewTextContent("steered reply")},
		}
	}
	s := provider.NewAssistantMessageEventStream(0)
	go func() {
		_ = s.Emit(ctx, provider.StreamDoneEvent{Message: final})
		s.Close()
	}()
	return s, nil
}

func TestRunSessionStartRunAppliesSteerMidTool(t *testing.T) {
	t.Setenv("PIGO_HOME", t.TempDir())
	store := newTestStore(t)
	bt := &steerBlockingTool{started: make(chan struct{}), release: make(chan struct{})}
	prov := &steerRecordingProvider{}

	s, _, err := newRunSessionWithStore(store, Options{
		Model:        "fake",
		ProviderName: "steer-fake",
		Provider:     prov,
		Tools:        []agentcore.AgentTool{bt},
	})
	if err != nil {
		t.Fatalf("newRunSessionWithStore: %v", err)
	}
	s.trust.SetSessionTrust(s.cwd)

	ch, _ := s.startRun("initial task")

	// Wait until the blocking tool starts, enqueue steering, then release it.
	select {
	case <-bt.started:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for tool to start")
	}
	s.steer.Enqueue("switch to concise output")
	close(bt.release)

	// Drain until runEndMsg arrives and verify steerAppliedMsg was emitted.
	sawSteerApplied := false
	timeout := time.After(5 * time.Second)
drainLoop:
	for {
		select {
		case msg := <-ch:
			if sa, ok := msg.(steerAppliedMsg); ok {
				if sa.count != 1 {
					t.Errorf("steerAppliedMsg.count = %d, want 1", sa.count)
				}
				sawSteerApplied = true
			}
			if _, ok := msg.(runEndMsg); ok {
				break drainLoop
			}
		case <-timeout:
			t.Fatal("timed out waiting for runEndMsg")
		}
	}

	if !sawSteerApplied {
		t.Fatal("expected steerAppliedMsg on bridge channel")
	}
	if len(prov.reqs) != 2 {
		t.Fatalf("provider calls = %d, want 2", len(prov.reqs))
	}
	sawSteeringText := false
	for _, msg := range prov.reqs[1].Context.Messages {
		if um, ok := msg.(agentcore.UserMessage); ok {
			if strings.Contains(agentcore.ContentToText(um.Content), "switch to concise output") {
				sawSteeringText = true
			}
		}
	}
	if !sawSteeringText {
		t.Fatalf("second provider turn did not receive queued steering guidance")
	}
}
