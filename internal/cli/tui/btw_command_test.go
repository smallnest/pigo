package tui

import (
	"context"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/provider"
	"github.com/smallnest/pigo/internal/session"
)

type btwTestProvider struct {
	reply string
}

func (p *btwTestProvider) Name() string             { return "faux" }
func (p *btwTestProvider) Models() []provider.Model { return nil }
func (p *btwTestProvider) StreamCompletion(ctx context.Context, req provider.CompletionRequest) (*provider.AssistantMessageEventStream, error) {
	final := agentcore.AssistantMessage{
		RoleField:  agentcore.RoleAssistant,
		Content:    agentcore.ContentList{agentcore.NewTextContent(p.reply)},
		StopReason: agentcore.StopReasonEndTurn,
	}
	s := provider.NewAssistantMessageEventStream(0)
	go func() {
		_ = s.Emit(ctx, provider.StreamDoneEvent{Message: final})
		s.Close()
	}()
	return s, nil
}

func newBtwTestModel(t *testing.T, reply string) (Model, *runSession) {
	t.Helper()
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	prov := &btwTestProvider{reply: reply}
	s, _, err := newRunSessionWithStore(store, Options{
		Model:        "faux",
		ProviderName: "faux",
		Provider:     prov,
		APIKey:       "sk-test",
	})
	if err != nil {
		t.Fatal(err)
	}
	s.agentCtx.Messages = agentcore.MessageList{
		agentcore.UserMessage{
			RoleField: agentcore.RoleUser,
			Content:   agentcore.ContentList{agentcore.NewTextContent("main question")},
		},
	}
	s.syncIdleMessages()

	m := NewModel(Options{Model: "faux", ProviderName: "faux", Provider: prov}).withSession(s, nil)
	m = apply(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})
	return m, s
}

func TestTUIBtwBottomOverlayUsageAskReplayAndIsolation(t *testing.T) {
	m, s := newBtwTestModel(t, "side answer 42")
	initialBlocks := len(m.transcript.blocks)

	// 1. Bare /btw with no history opens the bottom overlay with usage guidance.
	next, cmd := m.runSlash("/btw")
	m = next.(Model)
	if cmd != nil {
		t.Fatal("bare /btw without history should not launch a request")
	}
	if !m.btw.active {
		t.Fatal("expected bare /btw to open bottom overlay")
	}
	if len(m.transcript.blocks) != initialBlocks {
		t.Fatalf("bare /btw polluted transcript: got %d blocks, want %d", len(m.transcript.blocks), initialBlocks)
	}
	plain := ansi.Strip(m.View().Content)
	if !strings.Contains(plain, "Usage: /btw") || !strings.Contains(plain, "esc to close") {
		t.Fatalf("expected usage overlay with esc hint, got:\n%s", plain)
	}

	// Non-Esc keys must not dismiss the overlay.
	for _, kp := range []tea.KeyPressMsg{
		{Code: 'q', Text: "q"},
		keyPress("enter"),
		{Code: 'a', Text: "a"},
	} {
		next, _ = m.Update(kp)
		m = next.(Model)
		if !m.btw.active {
			t.Fatalf("key %q should not close /btw overlay", kp.String())
		}
	}
	next, _ = m.Update(keyPress("esc"))
	m = next.(Model)
	if m.btw.active {
		t.Fatal("esc should close /btw overlay")
	}

	// 2. /btw <question> opens loading overlay, then populates answer in place
	//    without touching the main transcript, conversation, or disk session.
	var copied string
	m.btwCopyFn = func(text string) tea.Cmd {
		copied = text
		return nil
	}
	next, cmd = m.runSlash("/btw what is the answer?")
	m = next.(Model)
	if cmd == nil {
		t.Fatal("expected /btw <question> to return a tea.Cmd")
	}
	if !m.btw.active || !m.btw.loading {
		t.Fatal("expected /btw overlay active and loading")
	}
	if plain = ansi.Strip(m.View().Content); !strings.Contains(plain, "Answering…") {
		t.Fatalf("expected loading state in overlay, got:\n%s", plain)
	}
	if len(m.transcript.blocks) != initialBlocks {
		t.Fatalf("/btw loading polluted transcript: got %d blocks, want %d", len(m.transcript.blocks), initialBlocks)
	}

	msg := cmd()
	next, _ = m.Update(msg)
	m = next.(Model)

	if len(m.transcript.blocks) != initialBlocks {
		t.Fatalf("/btw answer polluted transcript: got %d blocks, want %d", len(m.transcript.blocks), initialBlocks)
	}
	if len(s.agentCtx.Messages) != 1 {
		t.Fatalf("main conversation polluted: got %d messages, want 1", len(s.agentCtx.Messages))
	}
	if s.lastBtw == nil {
		t.Fatal("expected lastBtw retained for bare /btw replay")
	}
	view := m.View()
	if view.AltScreen {
		t.Fatal("expected /btw bottom overlay to stay in inline mode (AltScreen=false)")
	}
	if gotLines := strings.Count(view.Content, "\n") + 1; gotLines > 24 || gotLines < 7 {
		t.Fatalf("expected inline overlay rows in [7,24], got %d", gotLines)
	}
	plain = ansi.Strip(view.Content)
	for _, want := range []string{"/btw what is the answer?", "side answer 42", "c to copy · esc to close"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected %q in bottom overlay, got:\n%s", want, plain)
		}
	}

	// Pressing 'c' copies the answer and updates the footer indicator.
	next, _ = m.Update(tea.KeyPressMsg{Code: 'c', Text: "c"})
	m = next.(Model)
	if copied != "side answer 42" {
		t.Fatalf("copied = %q, want %q", copied, "side answer 42")
	}
	if plain = ansi.Strip(m.View().Content); !strings.Contains(plain, "copied · esc to close") {
		t.Fatalf("expected copied confirmation in footer, got:\n%s", plain)
	}

	// Dismissing with Esc and running bare /btw replays the prior side Q&A.
	next, _ = m.Update(keyPress("esc"))
	m = next.(Model)
	if m.btw.active {
		t.Fatal("esc should close /btw overlay")
	}
	next, _ = m.runSlash("/btw")
	m = next.(Model)
	if !m.btw.active {
		t.Fatal("bare /btw should reopen bottom overlay with prior Q&A")
	}
	plain = ansi.Strip(m.View().Content)
	if !strings.Contains(plain, "/btw what is the answer?") || !strings.Contains(plain, "side answer 42") {
		t.Fatalf("expected replayed Q&A in overlay, got:\n%s", plain)
	}
}

func TestTUIBtwOverlayEscDoesNotInterruptRunning(t *testing.T) {
	m, _ := newBtwTestModel(t, "non-blocking answer")
	initialBlocks := len(m.transcript.blocks)

	interrupted := false
	m.running = true
	m.interruptFn = func() {
		interrupted = true
	}

	m.input.SetValue("/btw")
	m.refreshSlashMenu()
	if !m.menu.active {
		t.Fatal("expected /btw visible in slash menu while running")
	}

	m.input.SetValue("/btw quick check")
	next, cmd := m.submitWhileRunning()
	m = next.(Model)
	if cmd == nil {
		t.Fatal("expected /btw while running to submit and return a tea.Cmd")
	}
	if !m.btw.active {
		t.Fatal("expected /btw bottom overlay active while running")
	}

	msg := cmd()
	next, _ = m.Update(msg)
	m = next.(Model)
	plain := ansi.Strip(m.View().Content)
	if !strings.Contains(plain, "non-blocking answer") {
		t.Fatalf("expected /btw answer in overlay while running, got:\n%s", plain)
	}
	if len(m.transcript.blocks) != initialBlocks {
		t.Fatalf("/btw while running polluted transcript: got %d blocks, want %d", len(m.transcript.blocks), initialBlocks)
	}

	// Esc must close the overlay without interrupting the active main run.
	next, _ = m.Update(keyPress("esc"))
	m = next.(Model)
	if m.btw.active {
		t.Fatal("esc should close /btw overlay")
	}
	if !m.running {
		t.Fatal("closing /btw overlay must leave m.running true")
	}
	if interrupted {
		t.Fatal("closing /btw overlay must not call interruptFn")
	}
}

func TestTUIBtwOverlayScrollsLongAnswerAndStaysWithinHeight(t *testing.T) {
	var lines []string
	for i := 1; i <= 30; i++ {
		lines = append(lines, fmt.Sprintf("line %02d of the side answer", i))
	}
	longAnswer := strings.Join(lines, "\n")

	m, _ := newBtwTestModel(t, longAnswer)
	next, cmd := m.runSlash("/btw give me many lines")
	m = next.(Model)
	if cmd == nil {
		t.Fatal("expected tea.Cmd for /btw")
	}
	msg := cmd()
	next, _ = m.Update(msg)
	m = next.(Model)

	view := m.View().Content
	if gotLines := strings.Count(view, "\n") + 1; gotLines > 24 || gotLines < 7 {
		t.Fatalf("expected inline overlay rows in [7,24], got %d", gotLines)
	}
	plain := ansi.Strip(view)
	if !strings.Contains(plain, "↑/↓ to scroll") {
		t.Fatalf("expected scroll hint in footer, got:\n%s", plain)
	}

	next, _ = m.Update(keyPress("down"))
	m = next.(Model)
	if m.btw.scroll != 1 {
		t.Fatalf("scroll after down = %d, want 1", m.btw.scroll)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	m = next.(Model)
	if m.btw.scroll != 6 {
		t.Fatalf("scroll after pgdown = %d, want 6", m.btw.scroll)
	}
	next, _ = m.Update(keyPress("up"))
	m = next.(Model)
	if m.btw.scroll != 5 {
		t.Fatalf("scroll after up = %d, want 5", m.btw.scroll)
	}
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	m = next.(Model)
	if m.btw.scroll != 0 {
		t.Fatalf("scroll after pgup = %d, want 0", m.btw.scroll)
	}
}

func TestTUIBtwNarrowTerminalAndMultilineQuestion(t *testing.T) {
	var p btwPanel
	p.openStatic("first line\nsecond line question", "a very long answer line that wraps cleanly", "", "")
	rendered, height, _, _ := p.layout(DefaultTheme(), 16, 10)
	lines := strings.Split(rendered, "\n")
	if len(lines) != height {
		t.Fatalf("line count = %d, layout height = %d", len(lines), height)
	}
	if height > 10 {
		t.Fatalf("height = %d exceeds maxHeight 10", height)
	}
	for i, ln := range lines {
		if w := ansi.StringWidth(ln); w > 16 {
			t.Errorf("line %d width = %d (>16): %q", i, w, ansi.Strip(ln))
		}
	}
}
