package cli

import (
	"context"
	"strings"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/agenttool"
	"github.com/smallnest/pigo/internal/cli/run"
	"github.com/smallnest/pigo/internal/runtime"
)

func IsVerify(line string) bool {
	f := strings.Fields(line)
	return len(f) > 0 && f[0] == "/verify"
}

func canVerify(h Host) bool {
	if h.Trust() == nil || !h.Trust().IsTrusted(h.Cwd()) || h.Registry() == nil {
		return false
	}
	tool, _ := h.Registry().Get("bash")
	_, ok := tool.(*agenttool.BashTool)
	return ok
}

func Verify(ctx context.Context, h Host, line string) string {
	if h.Verification() == nil {
		return "Verification unavailable: no active session."
	}
	if args := strings.Fields(line); len(args) == 4 && args[0] == "/verify" && args[1] == "--deep" && args[2] == "--agent" && !strings.HasPrefix(args[3], "-") {
		return h.Verification().VerifyWithReviewer(ctx, h.Header().ID, "/verify --deep", canVerify(h), h.Plan().Active(), run.IndependentReviewer(args[3]))
	}
	return h.Verification().Verify(ctx, h.Header().ID, line, canVerify(h), h.Plan().Active())
}

// WireDelivery installs the same task boundaries for REPL and TUI. The goal
// driver additionally accounts for the final tool turn and its token budget.
func WireDelivery(ctx context.Context, h Host, cfg *runtime.RunConfig, title, goalID string) {
	gate := h.Verification()
	if gate == nil {
		return
	}
	gate.Start(ctx, h.Header().ID, goalID, h.Plan().VerificationTask(title), canVerify(h))
	if hint := gate.ContractReminder(); hint != "" {
		cfg.Reminders = cfg.Reminders.Clone()
		cfg.Reminders.Register(runtime.NewOneShotReminder("acceptance", hint))
	}
	cfg.OnRunEnd = gate.EndRun
	cfg.BeforeDelivery = func(ctx context.Context, _ *agentcore.AgentContext, _ bool) []agentcore.AgentMessage {
		if !canVerify(h) {
			gate.Deny()
			return nil
		}
		return gate.Deliver(ctx, true)
	}
}
