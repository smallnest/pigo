package predict

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/provider"
)

type fakeProvider struct {
	calls   int
	req     provider.CompletionRequest
	reply   string
	stop    string
	errText string
}

func (p *fakeProvider) Name() string { return "fake" }
func (p *fakeProvider) Models() []provider.Model {
	return []provider.Model{{Provider: "fake", ID: "fake-model"}}
}
func (p *fakeProvider) StreamCompletion(ctx context.Context, req provider.CompletionRequest) (*provider.AssistantMessageEventStream, error) {
	p.calls++
	p.req = req
	stop := p.stop
	if stop == "" {
		stop = agentcore.StopReasonEndTurn
	}
	final := agentcore.AssistantMessage{
		RoleField:    agentcore.RoleAssistant,
		Content:      agentcore.ContentList{agentcore.NewTextContent(p.reply)},
		StopReason:   stop,
		ErrorMessage: p.errText,
	}
	stream := provider.NewAssistantMessageEventStream(0)
	go func() {
		_ = stream.Emit(ctx, provider.StreamStartEvent{Partial: final})
		_ = stream.Emit(ctx, provider.StreamDoneEvent{Message: final})
		stream.Close()
	}()
	return stream, nil
}

func TestNormalize(t *testing.T) {
	got := Normalize("  Next prompt:\n  \"Run the tests and fix failures\"  ")
	if got != "Run the tests and fix failures" {
		t.Errorf("Normalize = %q", got)
	}
	long := strings.Repeat("中", MaxChars+10)
	if got := Normalize(long); utf8.RuneCountInString(got) != MaxChars || !strings.HasSuffix(got, "…") {
		t.Errorf("long normalize = %d runes, want %d with ellipsis", utf8.RuneCountInString(got), MaxChars)
	}
}

func TestGenerate(t *testing.T) {
	p := &fakeProvider{reply: "Next prompt:\n  run the failing tests"}
	msgs := agentcore.MessageList{
		agentcore.UserMessage{RoleField: agentcore.RoleUser, Content: agentcore.ContentList{agentcore.NewTextContent("fix parser")}},
		agentcore.AssistantMessage{RoleField: agentcore.RoleAssistant, Content: agentcore.ContentList{agentcore.NewTextContent("Updated parser; tests are running.")}, StopReason: agentcore.StopReasonEndTurn},
	}
	before := len(msgs)
	got, err := Generate(context.Background(), Config{
		Provider:        p,
		Model:           "fake-model",
		APIKey:          "secret",
		MaxOutputTokens: 100,
		ServiceTier:     "fast",
	}, msgs)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if got != "run the failing tests" {
		t.Errorf("prediction = %q", got)
	}
	if len(msgs) != before {
		t.Fatalf("Generate mutated history: %d -> %d", before, len(msgs))
	}
	if p.calls != 1 || p.req.Model != "fake-model" || p.req.Config.APIKey != "secret" {
		t.Errorf("request = %+v", p.req)
	}
	if p.req.Config.ThinkingLevel != agentcore.ThinkingOff || p.req.Context.Tools != nil {
		t.Errorf("prediction must be isolated: config=%+v tools=%v", p.req.Config, p.req.Context.Tools)
	}
	if p.req.Config.Extra["max_tokens"] != 100 || p.req.Config.Extra["service_tier"] != "fast" {
		t.Errorf("extra = %#v", p.req.Config.Extra)
	}
	prompt := textOf(p.req.Context.Messages[0].(agentcore.UserMessage).Content)
	for _, want := range []string{"[User]: fix parser", "[Assistant]: Updated parser", "Predict the user's next message"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt missing %q:\n%s", want, prompt)
		}
	}
}

func TestGenerateNothingToPredict(t *testing.T) {
	p := &fakeProvider{reply: "nope"}
	_, err := Generate(context.Background(), Config{Provider: p, Model: "m"}, nil)
	if !errors.Is(err, ErrNothingToPredict) {
		t.Fatalf("err = %v, want ErrNothingToPredict", err)
	}
	if p.calls != 0 {
		t.Fatalf("provider calls = %d, want 0", p.calls)
	}
}

func TestGenerateProviderFailure(t *testing.T) {
	p := &fakeProvider{stop: agentcore.StopReasonError, errText: "bad key"}
	_, err := Generate(context.Background(), Config{Provider: p, Model: "m"}, agentcore.MessageList{
		agentcore.UserMessage{RoleField: agentcore.RoleUser, Content: agentcore.ContentList{agentcore.NewTextContent("hi")}},
	})
	if err == nil || !strings.Contains(err.Error(), "bad key") {
		t.Fatalf("err = %v, want provider failure", err)
	}
}

func TestBuildTranscriptStaysBounded(t *testing.T) {
	msgs := make(agentcore.MessageList, 0, 200)
	for i := 0; i < 100; i++ {
		msgs = append(msgs,
			agentcore.UserMessage{RoleField: agentcore.RoleUser, Content: agentcore.ContentList{agentcore.NewTextContent(strings.Repeat("u", 3000))}},
			agentcore.AssistantMessage{RoleField: agentcore.RoleAssistant, Content: agentcore.ContentList{agentcore.NewTextContent(strings.Repeat("a", 3000))}},
		)
	}
	got := buildTranscript(msgs)
	if n := utf8.RuneCountInString(got); n > maxPromptChars {
		t.Fatalf("transcript length = %d, want <= %d", n, maxPromptChars)
	}
	if !strings.Contains(got, "[Assistant]: ") || !strings.Contains(got, "[User]: ") {
		t.Fatal("bounded transcript should retain recent conversation entries")
	}
}
