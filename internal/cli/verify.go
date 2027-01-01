package cli

import (
	"context"
	"strings"

	"github.com/kballard/go-shellquote"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/agenttool"
	"github.com/smallnest/pigo/internal/cli/behaviorcmd"
	"github.com/smallnest/pigo/internal/cli/run"
	"github.com/smallnest/pigo/internal/cli/shellexec"
	"github.com/smallnest/pigo/internal/runtime"
)

// ReviewCommands are intercepted by both interactive frontends before prompt expansion.
var ReviewCommands = []runtime.SlashCommand{
	{Name: "verify", ArgumentHint: "[--deep [--agent CONNECTION] | --diff | --last | --status]", Description: "verify changes, compare the baseline or inspect settings and evidence. --agent sends source excerpts"},
	{Name: "auto", ArgumentHint: "plan|run|resume TASK [flags] | history", Description: "plan or verify a repair, compare candidates, resume a checkpoint or view project history"},
	{Name: "behavior", ArgumentHint: "diff|compete|distinguish|bisect|shrink", Description: "compare Git revisions and test competing implementations"},
	{Name: "cause", ArgumentHint: "analyze|minimize [BASE [TARGET]]", Description: "identify required changes and export a smaller repair"},
	{Name: "bench", ArgumentHint: "--count N [--ref REF]", Description: "replay Go history to measure missed regressions"},
}

func ReviewCommand(line string) string {
	if !strings.HasPrefix(strings.TrimSpace(line), "/") {
		return naturalReview(line).command
	}
	fields := strings.Fields(line)
	if len(fields) > 0 {
		for _, command := range ReviewCommands {
			if fields[0] == "/"+command.Name {
				return fields[0]
			}
		}
	}
	return ""
}

func RunReview(ctx context.Context, h Host, line string) string {
	if req := naturalReview(line); req.command != "" {
		if req.assist != "" {
			req = req.resolveIntent(ctx, h)
		}
		if req.hint != "" {
			return req.hint
		}
		var labels string
		if req.inferBase {
			if !canVerify(h) || h.Plan().Active() || h.Cwd() == "" {
				return "比较分支需要受信任的项目、内置 bash 工具和非只读会话。"
			}
			labels = "c1 = " + req.args[2] + "，c2 = " + req.args[3] + "\n"
			if err := req.resolveBase(ctx, h.Cwd()); err != nil {
				return err.Error()
			}
		}
		translated := shellquote.Join(append([]string{req.command}, req.args...)...)
		if req.command == "/verify" {
			return translated + "\n" + Verify(ctx, h, translated)
		}
		return labels + translated + "\n" + runReviewArgs(ctx, h, req.command, req.args)
	}
	return runReviewCommand(ctx, h, line)
}

func runReviewCommand(ctx context.Context, h Host, line string) string {
	name := ReviewCommand(line)
	if name == "/verify" {
		return Verify(ctx, h, line)
	}
	args, err := runtime.SplitArgs(strings.TrimPrefix(strings.TrimSpace(line), name))
	if err != nil {
		return name + ": " + err.Error()
	}
	return runReviewArgs(ctx, h, name, args)
}

func runReviewArgs(ctx context.Context, h Host, name string, args []string) string {
	buf := shellexec.NewLimitBuffer(64 << 10)
	behaviorcmd.Session(ctx, h.Cwd(), name, args, canVerify(h), h.Plan().Active(), buf)
	return strings.TrimSpace(buf.String())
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
