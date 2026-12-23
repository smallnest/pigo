package prompts

import (
	"strings"
	"testing"

	"github.com/smallnest/pigo/internal/cli"
	"github.com/smallnest/pigo/internal/runtime"
)

func TestPlanAndGoalBuiltinRegistration(t *testing.T) {
	reg := runtime.NewSlashRegistry()
	RegisterLiveCommands(reg, &cli.LiveConfig{Model: "test", ProviderName: "test"}, nil)

	for _, name := range []string{"plan", "goal"} {
		cmd, ok := reg.Lookup(name)
		if !ok {
			t.Fatalf("/%s command not registered", name)
		}
		if cmd.Source != runtime.SourceBuiltin {
			t.Errorf("/%s source = %v, want builtin", name, cmd.Source)
		}
		if cmd.ArgumentHint == "" {
			t.Errorf("/%s missing ArgumentHint", name)
		}
	}

	help, err := reg.ResolveOutcome("/help")
	if err != nil {
		t.Fatalf("/help error: %v", err)
	}
	for _, want := range []string{"/plan", "/goal", "cancel"} {
		if !strings.Contains(help.Message, want) {
			t.Errorf("/help output missing %q:\n%s", want, help.Message)
		}
	}
}
