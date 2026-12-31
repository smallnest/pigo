package tui

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/smallnest/pigo/internal/plugin"
)

func TestAskDialogSelectsOptionAndFreeText(t *testing.T) {
	req := plugin.AskRequest{Header: "Mode", Question: "Which one?", Options: []plugin.AskOption{{Label: "alpha", Description: "first"}, {Label: "beta"}}}
	reply := make(chan plugin.AskResponse, 1)
	m := NewModel(Options{Theme: "dark"})
	m = apply(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	m.ask.open(req, reply)

	next, _ := m.handleKey(keyPress("down"))
	m = next.(Model)
	next, _ = m.handleKey(keyPress("enter"))
	m = next.(Model)
	if m.ask.active {
		t.Fatal("dialog should close after confirm")
	}
	if got := <-reply; got.Answer != "beta" || got.Cancelled {
		t.Fatalf("answer = %+v, want beta", got)
	}

	reply2 := make(chan plugin.AskResponse, 1)
	m.ask.open(req, reply2)
	for _, ch := range "own" {
		next, _ = m.handleKey(tea.KeyPressMsg{Code: ch, Text: string(ch)})
		m = next.(Model)
	}
	next, _ = m.handleKey(keyPress("enter"))
	m = next.(Model)
	if got := <-reply2; got.Answer != "own" {
		t.Fatalf("typed answer = %+v, want own", got)
	}

	reply3 := make(chan plugin.AskResponse, 1)
	m.ask.open(req, reply3)
	next, _ = m.handleKey(keyPress("esc"))
	m = next.(Model)
	if got := <-reply3; !got.Cancelled || got.Answer != "" {
		t.Fatalf("cancel answer = %+v, want cancelled", got)
	}
}

func TestPluginAskMsgOpensDialogThroughUpdate(t *testing.T) {
	req := plugin.AskRequest{Question: "Continue?", Options: []plugin.AskOption{{Label: "yes"}, {Label: "no"}}}
	reply := make(chan plugin.AskResponse, 1)
	m := NewModel(Options{Theme: "dark"})
	m = apply(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	next, _ := m.Update(pluginAskMsg{req: req, reply: reply})
	m = next.(Model)
	if !m.ask.active || !m.modalActive() {
		t.Fatal("pluginAskMsg should open the modal")
	}
	if !strings.Contains(stripANSI(m.renderContent()), "Continue?") {
		t.Fatal("modal view missing question")
	}
	next, _ = m.Update(keyPress("enter"))
	m = next.(Model)
	if m.ask.active {
		t.Fatal("dialog should close after confirm")
	}
	if got := <-reply; got.Answer != "yes" {
		t.Fatalf("answer = %+v, want yes", got)
	}
}

func TestAskDialogMultiSelectAndRender(t *testing.T) {
	req := plugin.AskRequest{
		Question:    "Pick any",
		MultiSelect: true,
		Options:     []plugin.AskOption{{Label: "one"}, {Label: "two"}},
	}
	reply := make(chan plugin.AskResponse, 1)
	m := NewModel(Options{Theme: "dark"})
	m = apply(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	m.ask.open(req, reply)
	view := stripANSI(m.renderContent())
	if !strings.Contains(view, "Pick any") || !strings.Contains(view, "Space toggle") {
		t.Fatalf("dialog view missing question/hint:\n%s", view)
	}
	next, _ := m.handleKey(tea.KeyPressMsg{Code: ' ', Text: " "})
	m = next.(Model)
	next, _ = m.handleKey(keyPress("down"))
	m = next.(Model)
	next, _ = m.handleKey(tea.KeyPressMsg{Code: ' ', Text: " "})
	m = next.(Model)
	next, _ = m.handleKey(keyPress("enter"))
	m = next.(Model)
	if got := <-reply; got.Answer != "one, two" {
		t.Fatalf("multi answer = %+v, want one, two", got)
	}
}

func TestTUIAskerCancelsWhenContextDone(t *testing.T) {
	ch := make(chan tea.Msg, 1)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	asker := tuiAsker(ctx, ch)
	got, err := asker(context.Background(), plugin.AskRequest{Question: "q"})
	if err != nil || !got.Cancelled {
		t.Fatalf("got %+v, %v; want cancelled", got, err)
	}
}
