package prompts

import (
	"strings"
	"testing"

	"github.com/smallnest/pigo/internal/cli"
	"github.com/smallnest/pigo/internal/runtime"
)

func TestSteerCommandRegistrationAndOutcome(t *testing.T) {
	reg := runtime.NewSlashRegistry()
	RegisterLiveCommands(reg, &cli.LiveConfig{Model: "test", ProviderName: "test"}, nil)

	cmd, ok := reg.Lookup("steer")
	if !ok {
		t.Fatal("/steer command not registered")
	}
	if cmd.Source != runtime.SourceBuiltin {
		t.Errorf("steer source = %v, want builtin", cmd.Source)
	}

	help, err := reg.ResolveOutcome("/help")
	if err != nil {
		t.Fatalf("/help error: %v", err)
	}
	if !strings.Contains(help.Message, "/steer") {
		t.Errorf("/help output missing /steer:\n%s", help.Message)
	}

	// Bare /steer returns usage without starting a run.
	bare, err := reg.ResolveOutcome("/steer")
	if err != nil {
		t.Fatalf("bare /steer error: %v", err)
	}
	if bare.Prompt != "" {
		t.Errorf("bare /steer should not emit a prompt, got %q", bare.Prompt)
	}
	if !strings.Contains(bare.Message, "usage: /steer") {
		t.Errorf("bare /steer message = %q, want usage", bare.Message)
	}

	// /steer clear returns no-op status without starting a run.
	cleared, err := reg.ResolveOutcome("/steer clear")
	if err != nil {
		t.Fatalf("/steer clear error: %v", err)
	}
	if cleared.Prompt != "" {
		t.Errorf("/steer clear should not emit a prompt, got %q", cleared.Prompt)
	}
	if !strings.Contains(cleared.Message, "no queued steering") {
		t.Errorf("/steer clear message = %q, want no queued steering", cleared.Message)
	}

	// /steer <guidance> emits the formatted steering amendment prompt.
	guided, err := reg.ResolveOutcome("/steer keep existing public API")
	if err != nil {
		t.Fatalf("/steer guidance error: %v", err)
	}
	if guided.Message != "" {
		t.Errorf("/steer guidance message = %q, want empty", guided.Message)
	}
	want := runtime.FormatSteeringPrompt("keep existing public API")
	if guided.Prompt != want {
		t.Errorf("/steer guidance prompt =\n%s\nwant:\n%s", guided.Prompt, want)
	}
}
