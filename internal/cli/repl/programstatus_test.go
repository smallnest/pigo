package repl

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/programstatus"
	"github.com/smallnest/pigo/internal/provider"
)

func reportStates(t *testing.T, reports []string) []string {
	t.Helper()
	states := make([]string, 0, len(reports))
	for _, seq := range reports {
		if !strings.HasPrefix(seq, programstatus.OSCStart) || !strings.HasSuffix(seq, programstatus.ST) {
			t.Fatalf("report is not an OSC 7501 sequence: %q", seq)
		}
		body := strings.TrimSuffix(strings.TrimPrefix(seq, programstatus.OSCStart), programstatus.ST)
		state := ""
		for _, pair := range strings.Split(body, ":") {
			if k, v, ok := strings.Cut(pair, "="); ok && k == "state" {
				state = v
			}
		}
		states = append(states, state)
	}
	return states
}

func TestREPLProgramStatusLifecycle(t *testing.T) {
	deps, _ := newTestDeps(t, &replProvider{reply: "hi"})
	var reports []string
	deps.status = programstatus.New(func(seq string) {
		reports = append(reports, seq)
	})

	var out bytes.Buffer
	if err := runREPL(strings.NewReader("hello\n/exit\n"), &out, deps); err != nil {
		t.Fatalf("runREPL: %v", err)
	}
	states := reportStates(t, reports)
	if len(states) < 3 || states[0] != "idle" || states[len(states)-1] != "done" {
		t.Fatalf("states = %v, want idle ... done", states)
	}
	foundWorking := false
	for _, state := range states {
		if state == "working" {
			foundWorking = true
		}
	}
	if !foundWorking {
		t.Errorf("states = %v, want a working report", states)
	}
	if strings.Contains(out.String(), programstatus.OSCStart) {
		t.Errorf("OSC leaked into normal REPL output: %q", out.String())
	}
}

type failingProvider struct{}

func (p *failingProvider) Name() string { return "faux" }
func (p *failingProvider) Models() []provider.Model {
	return []provider.Model{{Provider: "faux", ID: "faux"}}
}
func (p *failingProvider) StreamCompletion(ctx context.Context, _ provider.CompletionRequest) (*provider.AssistantMessageEventStream, error) {
	final := agentcore.AssistantMessage{
		RoleField:    agentcore.RoleAssistant,
		StopReason:   agentcore.StopReasonError,
		ErrorMessage: "boom",
	}
	stream := provider.NewAssistantMessageEventStream(0)
	go func() {
		_ = stream.Emit(ctx, provider.StreamStartEvent{Partial: final})
		_ = stream.Emit(ctx, provider.StreamDoneEvent{Message: final})
		stream.Close()
	}()
	return stream, nil
}

func TestREPLProgramStatusError(t *testing.T) {
	deps, _ := newTestDeps(t, &failingProvider{})
	var reports []string
	deps.status = programstatus.New(func(seq string) {
		reports = append(reports, seq)
	})

	var out bytes.Buffer
	if err := runREPL(strings.NewReader("hello\n/exit\n"), &out, deps); err != nil {
		t.Fatalf("runREPL: %v", err)
	}
	states := reportStates(t, reports)
	if len(states) == 0 || states[len(states)-1] != "error" {
		t.Fatalf("states = %v, want final error", states)
	}
	if !strings.Contains(reports[len(reports)-1], "msg=Ym9vbQ==") {
		t.Errorf("final report = %q, want msg=%q", reports[len(reports)-1], "boom")
	}
}

func TestREPLProgramStatusNonTTYNoLeak(t *testing.T) {
	deps, _ := newTestDeps(t, &replProvider{reply: "hi"})
	var out bytes.Buffer
	if err := runREPL(strings.NewReader("hello\n/exit\n"), &out, deps); err != nil {
		t.Fatalf("runREPL: %v", err)
	}
	if strings.Contains(out.String(), programstatus.OSCStart) {
		t.Errorf("non-terminal writer received OSC 7501: %q", out.String())
	}
}
