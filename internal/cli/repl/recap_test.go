package repl

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/provider"
)

func TestREPLRecap(t *testing.T) {
	p := &replProvider{reply: "the current answer"}
	deps, _ := newTestDeps(t, p)
	var out bytes.Buffer
	if err := runREPL(strings.NewReader("hello\n/recap\n/exit\n"), &out, deps); err != nil {
		t.Fatalf("runREPL: %v", err)
	}
	if p.calls != 2 {
		t.Fatalf("provider calls = %d, want 2 (one turn + one recap)", p.calls)
	}
	if got := out.String(); !strings.Contains(got, "recap: the current answer") {
		t.Fatalf("REPL output missing recap, got:\n%s", got)
	}
	if got := len(deps.agentCtx.Messages); got != 2 {
		t.Fatalf("recap changed history: %d messages, want 2", got)
	}
}

func TestREPLRecapEmpty(t *testing.T) {
	p := &replProvider{reply: "should not be called"}
	deps, _ := newTestDeps(t, p)
	var out bytes.Buffer
	if err := runREPL(strings.NewReader("/recap\n/exit\n"), &out, deps); err != nil {
		t.Fatalf("runREPL: %v", err)
	}
	if p.calls != 0 {
		t.Fatalf("empty recap called provider %d times, want 0", p.calls)
	}
	if !strings.Contains(out.String(), "recap: nothing to recap yet") {
		t.Fatalf("empty recap output = %q", out.String())
	}
}

func TestREPLRecapGuard(t *testing.T) {
	p := &replProvider{reply: "should not be called"}
	deps, _ := newTestDeps(t, p)
	var out bytes.Buffer
	if err := runREPL(strings.NewReader("/recapfoo\n/exit\n"), &out, deps); err != nil {
		t.Fatalf("runREPL: %v", err)
	}
	if p.calls != 0 {
		t.Fatalf("/recapfoo called provider %d times, want 0", p.calls)
	}
	if strings.Contains(out.String(), "recap:") {
		t.Fatalf("/recapfoo must not trigger recap, got:\n%s", out.String())
	}
}

type blockingRecapProvider struct{}

func (blockingRecapProvider) Name() string             { return "blocking" }
func (blockingRecapProvider) Models() []provider.Model { return nil }
func (blockingRecapProvider) StreamCompletion(ctx context.Context, _ provider.CompletionRequest) (*provider.AssistantMessageEventStream, error) {
	stream := provider.NewAssistantMessageEventStream(0)
	go func() {
		<-ctx.Done()
		stream.SetError(ctx.Err())
		stream.Close()
	}()
	return stream, nil
}

func TestREPLRecapTimeout(t *testing.T) {
	deps, _ := newTestDeps(t, blockingRecapProvider{})
	deps.live.ProviderName = "blocking"
	deps.agentCtx.Messages = agentcore.MessageList{
		agentcore.UserMessage{
			RoleField: agentcore.RoleUser,
			Content:   agentcore.ContentList{agentcore.NewTextContent("hello")},
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()

	var out bytes.Buffer
	runRecap(ctx, &out, deps)
	if !strings.Contains(out.String(), "recap timed out") {
		t.Fatalf("timed-out recap output = %q", out.String())
	}
}

func TestREPLRecapUsageOnArguments(t *testing.T) {
	p := &replProvider{reply: "should not be called"}
	deps, _ := newTestDeps(t, p)
	var out bytes.Buffer
	if err := runREPL(strings.NewReader("/recap now\n/exit\n"), &out, deps); err != nil {
		t.Fatalf("runREPL: %v", err)
	}
	if p.calls != 0 {
		t.Fatalf("/recap with arguments called provider %d times, want 0", p.calls)
	}
	if !strings.Contains(out.String(), "usage: /recap") {
		t.Fatalf("/recap with arguments should print usage, got:\n%s", out.String())
	}
}
