package recap

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/digest"
	"github.com/smallnest/pigo/internal/provider"
)

type fakeProvider struct {
	calls    int
	req      provider.CompletionRequest
	reply    string
	stop     string
	errText  string
	buildErr error
}

func (p *fakeProvider) Name() string { return "fake" }
func (p *fakeProvider) Models() []provider.Model {
	return []provider.Model{{Provider: "fake", ID: "fake-model"}}
}
func (p *fakeProvider) StreamCompletion(ctx context.Context, req provider.CompletionRequest) (*provider.AssistantMessageEventStream, error) {
	p.calls++
	p.req = req
	if p.buildErr != nil {
		return nil, p.buildErr
	}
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
	got := Normalize("  Recap:\n  Working on **tests**\tand the next step.  ")
	if got != "Working on **tests** and the next step." {
		t.Errorf("Normalize = %q", got)
	}

	long := strings.Repeat("中", MaxChars+10)
	got = Normalize(long)
	if n := utf8.RuneCountInString(got); n != MaxChars {
		t.Errorf("long recap runes = %d, want %d", n, MaxChars)
	}
	if !strings.HasSuffix(got, "…") {
		t.Errorf("long recap = %q, want ellipsis", got)
	}
}

func TestTurnCountAndEligibility(t *testing.T) {
	msgs := agentcore.MessageList{
		agentcore.UserMessage{RoleField: agentcore.RoleUser},
		agentcore.AssistantMessage{RoleField: agentcore.RoleAssistant},
		agentcore.UserMessage{RoleField: agentcore.RoleUser},
		agentcore.ToolResultMessage{RoleField: agentcore.RoleToolResult},
		agentcore.AssistantMessage{RoleField: agentcore.RoleAssistant},
		agentcore.UserMessage{RoleField: agentcore.RoleUser},
	}
	if got := TurnCount(msgs); got != 2 {
		t.Fatalf("TurnCount = %d, want 2", got)
	}
	// MinAutoTurns is 1: a single completed turn already justifies a recap.
	if !EligibleForAuto(msgs) {
		t.Fatal("completed turns should be eligible for auto recap")
	}
	if EligibleForAuto(agentcore.MessageList{agentcore.UserMessage{RoleField: agentcore.RoleUser}}) {
		t.Fatal("an unanswered prompt must not be eligible for auto recap")
	}
}

func TestTurnCountIgnoresIncompleteReplies(t *testing.T) {
	msgs := agentcore.MessageList{
		agentcore.UserMessage{RoleField: agentcore.RoleUser},
		agentcore.AssistantMessage{RoleField: agentcore.RoleAssistant, StopReason: agentcore.StopReasonError},
		agentcore.UserMessage{RoleField: agentcore.RoleUser},
		agentcore.AssistantMessage{RoleField: agentcore.RoleAssistant, StopReason: agentcore.StopReasonAborted},
		agentcore.UserMessage{RoleField: agentcore.RoleUser},
		agentcore.AssistantMessage{RoleField: agentcore.RoleAssistant, StopReason: agentcore.StopReasonToolUse},
		agentcore.ToolResultMessage{RoleField: agentcore.RoleToolResult},
		agentcore.AssistantMessage{RoleField: agentcore.RoleAssistant, StopReason: agentcore.StopReasonEndTurn},
	}
	if got := TurnCount(msgs); got != 1 {
		t.Fatalf("TurnCount = %d, want 1 successful turn", got)
	}
	if !EligibleForAuto(msgs) {
		t.Fatal("one successful turn should be eligible for auto recap")
	}
	if EligibleForAuto(msgs[:6]) {
		t.Fatal("only errored/aborted/tool-use replies must not be eligible for auto recap")
	}
}

func TestGenerate(t *testing.T) {
	p := &fakeProvider{reply: "Recap: fixing tests\nand waiting for CI"}
	msgs := agentcore.MessageList{
		agentcore.UserMessage{
			RoleField: agentcore.RoleUser,
			Content:   agentcore.ContentList{agentcore.NewTextContent("fix the failing tests")},
		},
		agentcore.AssistantMessage{
			RoleField:  agentcore.RoleAssistant,
			Content:    agentcore.ContentList{agentcore.NewTextContent("Updated the parser; tests are running.")},
			StopReason: agentcore.StopReasonEndTurn,
		},
	}
	before := len(msgs)
	got, err := Generate(context.Background(), Config{
		Provider:        p,
		Model:           "fake-model",
		APIKey:          "secret",
		MaxOutputTokens: 128,
		ServiceTier:     "fast",
	}, msgs)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if got != "fixing tests and waiting for CI" {
		t.Errorf("recap = %q", got)
	}
	if len(msgs) != before {
		t.Fatalf("Generate mutated history: len %d -> %d", before, len(msgs))
	}
	if p.calls != 1 {
		t.Fatalf("provider calls = %d, want 1", p.calls)
	}
	if p.req.Model != "fake-model" || p.req.Config.APIKey != "secret" {
		t.Errorf("request = %+v", p.req)
	}
	if p.req.Config.ThinkingLevel != agentcore.ThinkingOff {
		t.Errorf("recap thinking level = %q, want off", p.req.Config.ThinkingLevel)
	}
	if p.req.Context.Tools != nil {
		t.Errorf("recap request must not expose tools: %+v", p.req.Context.Tools)
	}
	if p.req.Config.Extra["max_tokens"] != 128 || p.req.Config.Extra["service_tier"] != "fast" {
		t.Errorf("extra = %#v", p.req.Config.Extra)
	}
	prompt := digest.TextOf(p.req.Context.Messages[0].(agentcore.UserMessage).Content)
	for _, want := range []string{"[User]: fix the failing tests", "[Assistant]: Updated the parser", "under 400 characters"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt missing %q:\n%s", want, prompt)
		}
	}
}

func TestGenerateNothingToRecap(t *testing.T) {
	p := &fakeProvider{reply: "should not be called"}
	_, err := Generate(context.Background(), Config{Provider: p, Model: "fake-model"}, nil)
	if !errors.Is(err, ErrNothingToRecap) {
		t.Fatalf("error = %v, want ErrNothingToRecap", err)
	}
	if p.calls != 0 {
		t.Fatalf("provider calls = %d, want 0", p.calls)
	}
}

func TestGenerateProviderFailure(t *testing.T) {
	p := &fakeProvider{reply: "", stop: agentcore.StopReasonError, errText: "bad key"}
	_, err := Generate(context.Background(), Config{Provider: p, Model: "fake-model"}, agentcore.MessageList{
		agentcore.UserMessage{RoleField: agentcore.RoleUser, Content: agentcore.ContentList{agentcore.NewTextContent("hi")}},
	})
	if err == nil || !strings.Contains(err.Error(), "bad key") {
		t.Fatalf("error = %v, want provider failure", err)
	}
}

func TestRequestTimeoutIsThreeMinutes(t *testing.T) {
	if RequestTimeout != 3*time.Minute {
		t.Fatalf("RequestTimeout = %v, want 3m", RequestTimeout)
	}
}

func TestGenerateErrorsCarryNoPackagePrefix(t *testing.T) {
	// Callers render their own "recap failed: " label, so a prefixed error would
	// print the word twice.
	p := &fakeProvider{reply: "", stop: agentcore.StopReasonError, errText: "bad key"}
	_, err := Generate(context.Background(), Config{Provider: p, Model: "fake-model"}, agentcore.MessageList{
		agentcore.UserMessage{RoleField: agentcore.RoleUser, Content: agentcore.ContentList{agentcore.NewTextContent("hi")}},
	})
	if err == nil {
		t.Fatal("expected a provider failure")
	}
	if strings.HasPrefix(err.Error(), "recap:") {
		t.Fatalf("error = %q, want no package prefix", err.Error())
	}
	if !strings.HasPrefix(ErrNothingToRecap.Error(), "nothing") {
		t.Fatalf("ErrNothingToRecap = %q, want no package prefix", ErrNothingToRecap)
	}
	for _, sentinel := range []error{ErrEmptyOutput, ErrTruncated} {
		if strings.HasPrefix(sentinel.Error(), "recap:") {
			t.Fatalf("sentinel %q must not carry a package prefix", sentinel)
		}
	}
}

func TestGenerateTruncatedBeforeText(t *testing.T) {
	// A reasoning model that spent its whole budget on the hidden channel
	// replies with stop_reason=length and no text; the error must say it was
	// truncated, not that the model produced nothing.
	p := &fakeProvider{reply: "", stop: agentcore.StopReasonLength}
	_, err := Generate(context.Background(), Config{Provider: p, Model: "o3-mini"}, agentcore.MessageList{
		agentcore.UserMessage{RoleField: agentcore.RoleUser, Content: agentcore.ContentList{agentcore.NewTextContent("hi")}},
	})
	if !errors.Is(err, ErrTruncated) {
		t.Fatalf("error = %v, want ErrTruncated", err)
	}
}

func TestGenerateEmptyOutput(t *testing.T) {
	p := &fakeProvider{reply: "   ", stop: agentcore.StopReasonEndTurn}
	_, err := Generate(context.Background(), Config{Provider: p, Model: "fake-model"}, agentcore.MessageList{
		agentcore.UserMessage{RoleField: agentcore.RoleUser, Content: agentcore.ContentList{agentcore.NewTextContent("hi")}},
	})
	if !errors.Is(err, ErrEmptyOutput) {
		t.Fatalf("error = %v, want ErrEmptyOutput", err)
	}
}

// TestGenerateTruncatedWithTextStillUsable: a length stop that did emit text
// (a long but valid recap) is normalized and returned, not rejected.
func TestGenerateTruncatedWithTextStillUsable(t *testing.T) {
	p := &fakeProvider{reply: "working on the parser", stop: agentcore.StopReasonLength}
	got, err := Generate(context.Background(), Config{Provider: p, Model: "fake-model"}, agentcore.MessageList{
		agentcore.UserMessage{RoleField: agentcore.RoleUser, Content: agentcore.ContentList{agentcore.NewTextContent("hi")}},
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if got != "working on the parser" {
		t.Fatalf("recap = %q", got)
	}
}

func TestGenerateOutputCapByModelKind(t *testing.T) {
	msgs := agentcore.MessageList{
		agentcore.UserMessage{RoleField: agentcore.RoleUser, Content: agentcore.ContentList{agentcore.NewTextContent("hi")}},
	}
	tests := []struct {
		name       string
		model      string
		liveMax    int
		wantMaxTok int
	}{
		{name: "plain model", model: "deepseek-chat", wantMaxTok: maxRecapTokens},
		{name: "reasoning model", model: "gpt-5", wantMaxTok: maxRecapReasoningTokens},
		{name: "reasoning model with provider prefix", model: "openai/o3-mini", wantMaxTok: maxRecapReasoningTokens},
		{name: "live cap below the floor wins", model: "gpt-5", liveMax: 256, wantMaxTok: 256},
		{name: "live cap above the floor is ignored", model: "deepseek-chat", liveMax: 8192, wantMaxTok: maxRecapTokens},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &fakeProvider{reply: "a recap"}
			if _, err := Generate(context.Background(), Config{
				Provider:        p,
				Model:           tt.model,
				MaxOutputTokens: tt.liveMax,
			}, msgs); err != nil {
				t.Fatalf("Generate: %v", err)
			}
			if got := p.req.Config.Extra["max_tokens"]; got != tt.wantMaxTok {
				t.Fatalf("max_tokens = %v, want %d", got, tt.wantMaxTok)
			}
		})
	}
}
