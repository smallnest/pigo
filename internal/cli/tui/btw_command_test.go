package tui

import (
	"context"
	"strings"
	"testing"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/cli/btw"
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

func TestTUIBtwUsageAskReplayAndIsolation(t *testing.T) {
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	prov := &btwTestProvider{reply: "side answer 42"}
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

	// 1. Bare /btw with no history prints usage guidance.
	next, cmd := m.runSlash("/btw")
	m = next.(Model)
	if cmd != nil {
		t.Fatal("bare /btw without history should not launch a request")
	}
	if joined := strings.Join(blockTexts(m.transcript), "\n"); !strings.Contains(joined, "usage: /btw") {
		t.Fatalf("expected usage hint, got:\n%s", joined)
	}

	// 2. /btw <question> executes against a copy, renders the answer, and leaves
	//    the main conversation and disk session untouched.
	next, cmd = m.runSlash("/btw what is the answer?")
	m = next.(Model)
	if cmd == nil {
		t.Fatal("expected /btw <question> to return a tea.Cmd")
	}
	msg := cmd()
	next, _ = m.Update(msg)
	m = next.(Model)

	joined := strings.Join(blockTexts(m.transcript), "\n")
	if !strings.Contains(joined, btw.BtwHeader) || !strings.Contains(joined, "side answer 42") {
		t.Fatalf("expected side answer rendered in transcript:\n%s", joined)
	}
	if len(s.agentCtx.Messages) != 1 {
		t.Fatalf("main conversation polluted: got %d messages, want 1", len(s.agentCtx.Messages))
	}
	if s.lastBtw == nil {
		t.Fatal("expected lastBtw retained for bare /btw replay")
	}

	// 3. Bare /btw replays the prior side Q&A.
	next, _ = m.runSlash("/btw")
	m = next.(Model)
	joined = strings.Join(blockTexts(m.transcript), "\n")
	if !strings.Contains(joined, "you: what is the answer?") {
		t.Fatalf("expected replayed side question, got:\n%s", joined)
	}
}

func TestTUIBtwAllowedWhileRunning(t *testing.T) {
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	prov := &btwTestProvider{reply: "non-blocking answer"}
	s, _, err := newRunSessionWithStore(store, Options{
		Model:        "faux",
		ProviderName: "faux",
		Provider:     prov,
		APIKey:       "sk-test",
	})
	if err != nil {
		t.Fatal(err)
	}
	m := NewModel(Options{Model: "faux", ProviderName: "faux", Provider: prov}).withSession(s, nil)
	m.running = true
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
	msg := cmd()
	next, _ = m.Update(msg)
	m = next.(Model)
	if !strings.Contains(strings.Join(blockTexts(m.transcript), "\n"), "non-blocking answer") {
		t.Fatal("expected /btw answer while main run is active")
	}
}
