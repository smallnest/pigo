package swarm

import (
	"strings"
	"testing"

	"github.com/smallnest/pigo/internal/cli/config"
	"github.com/smallnest/pigo/internal/provider"
)

func TestParseSwarmCommand(t *testing.T) {
	cmd, err := ParseCommand("")
	if err != nil || cmd.Kind != CmdStatus {
		t.Fatalf("empty = (%+v, %v), want CmdStatus", cmd, err)
	}
	cmd, err = ParseCommand("models")
	if err != nil || cmd.Kind != CmdModels {
		t.Fatalf("models = (%+v, %v), want CmdModels", cmd, err)
	}
	cmd, err = ParseCommand("--models deepseek-chat,claude-sonnet-4-6 -n 2 -w --thinking high audit auth")
	if err != nil {
		t.Fatalf("launch parse: %v", err)
	}
	if cmd.Kind != CmdLaunch || len(cmd.Models) != 2 || cmd.Workers != 2 || !cmd.Worktree || cmd.ThinkingLevel != "high" || cmd.Goal != "audit auth" {
		t.Fatalf("unexpected parsed launch command: %+v", cmd)
	}
	if _, err := ParseCommand("--unknown-flag foo"); err == nil {
		t.Fatal("expected error for unknown flag")
	}
	if _, err := ParseCommand("-m fast"); err == nil {
		t.Fatal("expected error for launch without goal")
	}
}

func TestExecuteSwarmCommandValidationAndPrompt(t *testing.T) {
	// Nil manager returns explicit error (--no-tools / disallowed).
	msg, prompt, err := ExecuteCommand(nil, "status")
	if err == nil || prompt != "" || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("nil mgr = (%q, %q, %v)", msg, prompt, err)
	}

	resolver := NewLLMResolver(func() ParentLLM {
		return ParentLLM{Model: "claude-opus-4-8", ProviderName: "anthropic"}
	}, config.FileConfig{
		Swarm: config.SwarmConfig{Models: map[string]string{"fast": "deepseek-chat"}},
	}, func(string) string { return "" })

	mgr := NewManager(ManagerConfig{RepoRoot: t.TempDir(), Resolver: resolver})
	defer mgr.Close()

	// Unconfigured provider fails fast before launching coordinator.
	msg, prompt, err = ExecuteCommand(mgr, "-m fast refactor pkg")
	if err == nil || prompt != "" || !strings.Contains(err.Error(), "DEEPSEEK_API_KEY") {
		t.Fatalf("expected missing key error, got msg=%q prompt=%q err=%v", msg, prompt, err)
	}

	// Enable fake stream override to verify coordinator prompt construction
	// and default model / reset / status / models commands.
	resolver.SetStreamOverrideForTest(func(ResolvedLLM) provider.StreamFn {
		return fakeTextStream("ok")
	})

	msg, prompt, err = ExecuteCommand(mgr, "model fast")
	if err != nil || prompt != "" || !strings.Contains(msg, "deepseek-chat") {
		t.Fatalf("model fast = (%q, %q, %v)", msg, prompt, err)
	}
	msg, prompt, err = ExecuteCommand(mgr, "model inherit")
	if err != nil || prompt != "" || !strings.Contains(msg, "cleared") {
		t.Fatalf("model inherit = (%q, %q, %v)", msg, prompt, err)
	}
	msg, prompt, err = ExecuteCommand(mgr, "--models fast,claude-opus-4-8 -n 2 -w audit auth")
	if err != nil || msg == "" || !strings.Contains(prompt, "audit auth") || !strings.Contains(prompt, `workspace: "worktree"`) {
		t.Fatalf("launch = (%q, %q, %v)", msg, prompt, err)
	}
	msg, prompt, err = ExecuteCommand(mgr, "status")
	if err != nil || prompt != "" || !strings.Contains(msg, "no workers yet") {
		t.Fatalf("status = (%q, %q, %v)", msg, prompt, err)
	}
	msg, prompt, err = ExecuteCommand(mgr, "reset")
	if err != nil || prompt != "" || !strings.Contains(msg, "reset") {
		t.Fatalf("reset = (%q, %q, %v)", msg, prompt, err)
	}
}

func TestSwarmBoardSubcommands(t *testing.T) {
	resolver := NewLLMResolver(func() ParentLLM {
		return ParentLLM{Model: "claude-opus-4-8", ProviderName: "anthropic"}
	}, config.FileConfig{}, func(string) string { return "" })
	mgr := NewManager(ManagerConfig{RepoRoot: t.TempDir(), Resolver: resolver})
	defer mgr.Close()

	// Empty board message.
	msg, prompt, err := ExecuteCommand(mgr, "board")
	if err != nil || prompt != "" || msg != "board is empty" {
		t.Fatalf("empty board = (%q, %q, %v)", msg, prompt, err)
	}

	// Post with @target shorthand and --to flag.
	msg, prompt, err = ExecuteCommand(mgr, "board post @coder check nil pointer")
	if err != nil || prompt != "" || !strings.Contains(msg, "posted #1 to coder") {
		t.Fatalf("post @coder = (%q, %q, %v)", msg, prompt, err)
	}
	msg, prompt, err = ExecuteCommand(mgr, "board post --to all sync up")
	if err != nil || prompt != "" || !strings.Contains(msg, "posted #2 to all") {
		t.Fatalf("post --to all = (%q, %q, %v)", msg, prompt, err)
	}
	mgr.PostBoard("reviewer", "coordinator", "result", "LGTM")

	// Filter by --from and --kind.
	msg, _, err = ExecuteCommand(mgr, "board --from reviewer --kind result")
	if err != nil || !strings.Contains(msg, "LGTM") || strings.Contains(msg, "sync up") {
		t.Fatalf("filtered board = (%q, %v)", msg, err)
	}

	// Limit positional integer.
	msg, _, err = ExecuteCommand(mgr, "board 1")
	if err != nil || !strings.Contains(msg, "LGTM") || strings.Contains(msg, "check nil pointer") {
		t.Fatalf("board 1 = (%q, %v)", msg, err)
	}

	// Filter matching nothing reports distinct message.
	msg, _, err = ExecuteCommand(mgr, "board --from nobody")
	if err != nil || msg != "no board entries match filter" {
		t.Fatalf("no-match board = (%q, %v)", msg, err)
	}

	// Error cases return non-nil error.
	if _, _, err := ExecuteCommand(mgr, "board post"); err == nil || !strings.Contains(err.Error(), "requires a message") {
		t.Fatalf("empty post err = %v", err)
	}
	if _, _, err := ExecuteCommand(mgr, "board --bogus"); err == nil || !strings.Contains(err.Error(), "unknown /swarm board flag") {
		t.Fatalf("bogus flag err = %v", err)
	}

	// Clear resets board.
	msg, _, err = ExecuteCommand(mgr, "board clear")
	if err != nil || !strings.Contains(msg, "cleared") {
		t.Fatalf("board clear = (%q, %v)", msg, err)
	}
	msg, _, err = ExecuteCommand(mgr, "board")
	if err != nil || msg != "board is empty" {
		t.Fatalf("after clear = (%q, %v)", msg, err)
	}
}
