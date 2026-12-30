// Tests for the User-Agent pigo sends. A gateway in front of a provider tells
// its callers apart by it — magpie names the agent in its usage by it — so it
// has to be on every request shape pigo makes, not just one.
package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/smallnest/pigo/internal/agentcore"
)

func TestSetVersionFillsUserAgent(t *testing.T) {
	t.Cleanup(func() { SetVersion("dev") })

	if got := UserAgent(); got != "pigo/dev" {
		t.Errorf("default UserAgent = %q, want pigo/dev", got)
	}
	SetVersion("0.5.41")
	if got := UserAgent(); got != "pigo/0.5.41" {
		t.Errorf("UserAgent = %q, want pigo/0.5.41", got)
	}
	// A source build reports version "dev" rather than an empty "pigo/".
	for _, v := range []string{"", "   "} {
		SetVersion(v)
		if got := UserAgent(); got != "pigo/dev" {
			t.Errorf("SetVersion(%q) → UserAgent %q, want pigo/dev", v, got)
		}
	}
}

func TestChatCompletionsSendsUserAgent(t *testing.T) {
	t.Cleanup(func() { SetVersion("dev") })
	SetVersion("0.5.41")
	cs := newCaptureServer(t, openaiToolCallSSE)
	p := NewOpenRouterProvider(cs.srv.URL, []Model{{Provider: "openrouter", ID: "openai/gpt-4o"}})

	stream, err := p.StreamCompletion(context.Background(), CompletionRequest{
		Model: "openai/gpt-4o",
		Context: LlmContext{Messages: agentcore.MessageList{
			agentcore.UserMessage{RoleField: agentcore.RoleUser, Content: agentcore.ContentList{agentcore.NewTextContent("hi")}},
		}},
		Config: StreamConfig{APIKey: "sk-test"},
	})
	if err != nil {
		t.Fatalf("StreamCompletion: %v", err)
	}
	drainStream(t, stream)

	if got := cs.headers.Get("User-Agent"); got != "pigo/0.5.41" {
		t.Errorf("User-Agent = %q, want pigo/0.5.41", got)
	}
}

func TestAnthropicMessagesSendsUserAgent(t *testing.T) {
	t.Cleanup(func() { SetVersion("dev") })
	SetVersion("0.5.41")
	cs := newCaptureServer(t, "")
	p := NewAnthropicProvider(cs.srv.URL, nil)

	stream, err := p.StreamCompletion(context.Background(), CompletionRequest{
		Model: "claude-sonnet-4",
		Context: LlmContext{Messages: agentcore.MessageList{
			agentcore.UserMessage{RoleField: agentcore.RoleUser, Content: agentcore.ContentList{agentcore.NewTextContent("hi")}},
		}},
		Config: StreamConfig{APIKey: "sk-ant-test"},
	})
	if err != nil {
		t.Fatalf("StreamCompletion: %v", err)
	}
	drainStream(t, stream)

	if cs.path != "/messages" {
		t.Errorf("path = %q, want /messages", cs.path)
	}
	if got := cs.headers.Get("User-Agent"); got != "pigo/0.5.41" {
		t.Errorf("User-Agent = %q, want pigo/0.5.41", got)
	}
}

func TestResponsesSendsUserAgent(t *testing.T) {
	t.Cleanup(func() { SetVersion("dev") })
	SetVersion("0.5.41")
	var gotUA string
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		gotUA = r.Header.Get("User-Agent")
		return sseResponse(completedFrame("ok", "resp_1", "gpt-5", 1, 1)), nil
	})
	d := newResponsesTestDriver("https://api.openai.test/v1", rt)

	stream, err := d.StreamCompletion(context.Background(), CompletionRequest{
		Model:   "gpt-5",
		Context: LlmContext{Messages: agentcore.MessageList{userMsg("hi")}},
		Config:  StreamConfig{APIKey: "sk-test"},
	})
	if err != nil {
		t.Fatalf("StreamCompletion: %v", err)
	}
	drain(t, stream)

	// The SDK sends "OpenAI/Go <version>" unless overridden; pigo's own must win.
	if gotUA != "pigo/0.5.41" {
		t.Errorf("User-Agent = %q, want pigo/0.5.41", gotUA)
	}
}

func TestModelDiscoverySendsUserAgent(t *testing.T) {
	t.Cleanup(func() { SetVersion("dev") })
	SetVersion("0.5.41")
	var gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"glm-5.3"}]}`))
	}))
	defer srv.Close()

	if _, err := FetchRemoteModels(context.Background(), srv.URL+"/v1", "openai", "test-key"); err != nil {
		t.Fatalf("FetchRemoteModels: %v", err)
	}
	if gotUA != "pigo/0.5.41" {
		t.Errorf("User-Agent = %q, want pigo/0.5.41", gotUA)
	}
}
