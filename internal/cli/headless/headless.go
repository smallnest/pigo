// This file is the headless run driver: the print / stream-json run path
// (US-020) extracted from the CLI dispatch seam (#363). dispatch resolves the
// output mode and the run environment, then hands off to Run, which wires the
// session, prompt, thinking level, and provider credentials into a
// runtime.HeadlessConfig and executes one run. Plugin slash commands and output
// mode parsing live here because they are specific to the headless path.
package headless

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/agenttool"
	"github.com/smallnest/pigo/internal/cli/run"
	"github.com/smallnest/pigo/internal/cli/ui"
	"github.com/smallnest/pigo/internal/plugin"
	"github.com/smallnest/pigo/internal/programstatus"
	"github.com/smallnest/pigo/internal/provider"
	"github.com/smallnest/pigo/internal/runtime"
	"github.com/smallnest/pigo/internal/subagentstatus"
	"github.com/smallnest/pigo/internal/swarm"
)

// RunParams carries the resolved inputs for one headless run. Mode and Env are
// resolved by the caller (dispatch) — Mode via ParseOutputMode, Env via
// run.SetupEnv — so their distinct exit codes stay at the call site; Run owns
// the rest of the run lifecycle.
type RunParams struct {
	Approve         bool
	Mode            runtime.HeadlessMode
	Env             run.Env
	Prompt          string
	Name            string
	Model           string
	APIKey          string
	Connection      string
	BaseURL         string
	Protocol        string
	ThinkingLevel   string
	ContextWindow   int
	MaxOutputTokens int
	ServiceTier     string
	ResumeID        string
	SessionID       string
}

// Run executes one headless run over p.Prompt, writing agent output to out and
// diagnostics to errOut, and returns a process exit code (0 = success). The run
// is backed by a session so its id appears in the first stream-json event and it
// can be resumed with --resume/--continue; a resumed session seeds its prior
// messages ahead of the new prompt.
func Run(ctx context.Context, p RunParams, out, errOut io.Writer) int {
	env := p.Env

	// Resolve the effective reasoning-effort level through the layered config
	// chain (default < global < project < env < --thinking-level flag) before
	// binding the resolver or handling /swarm so inheriting children and
	// /swarm commands see the real runtime configuration.
	thinking, err := run.ResolveThinkingLevel(p.ThinkingLevel)
	if err != nil {
		fmt.Fprintf(errOut, "pigo: %v\n", err)
		return 2
	}

	// Resolve the API key by provider name from the environment (never logged).
	// An explicit --api-key overrides env/config for the resolved provider.
	creds := provider.NewCredentialStore(nil)
	creds.SetOverride(env.ProviderName, p.APIKey)

	if env.Resolver != nil {
		env.Resolver.BindParent(func() swarm.ParentLLM {
			return swarm.ParentLLM{
				Model:           p.Model,
				ProviderName:    env.ProviderName,
				Provider:        env.Provider,
				BaseURL:         p.BaseURL,
				Protocol:        p.Protocol,
				ThinkingLevel:   thinking,
				ContextWindow:   p.ContextWindow,
				MaxOutputTokens: p.MaxOutputTokens,
				ServiceTier:     p.ServiceTier,
				GetAPIKey:       creds.GetAPIKey,
			}
		})
	}

	// Handle /swarm commands directly in headless mode so `pigo -p "/swarm models"`
	// prints the catalog and exits cleanly, while `pigo -p "/swarm <goal>"` runs
	// the coordinator prompt. Under a tool_profile preset, env.Swarm stays set
	// so /swarm still works and attaches the swarm tool only when launched.
	// Explicit --disallowed-tools swarm / --allowed-tools leaves both nil.
	if trimmed := strings.TrimSpace(p.Prompt); trimmed == "/swarm" || strings.HasPrefix(trimmed, "/swarm ") {
		args := strings.TrimSpace(strings.TrimPrefix(trimmed, "/swarm"))
		swarmMgr := run.SwarmFromTools(env.Tools)
		if swarmMgr == nil {
			swarmMgr = env.Swarm
		}
		msg, prompt, serr := swarm.ExecuteCommand(swarmMgr, args)
		if serr != nil {
			fmt.Fprintf(errOut, "pigo: %v\n", serr)
			return 2
		}
		if prompt == "" {
			if msg != "" {
				fmt.Fprintln(out, msg)
			}
			return 0
		}
		if msg != "" {
			fmt.Fprintln(errOut, msg)
		}
		env.Tools, _ = run.EnsureSwarmTool(env.Tools, swarmMgr)
		p.Prompt = prompt
	}
	// Best-effort plugin slash-command support in headless mode: if the prompt is
	// a "/cmd ..." naming a plugin command, invoke it, print its notifications to
	// errOut, and use the returned prompt for this run (appending the raw args if
	// the command produced no prompt). Headless has no turn injection, so
	// appending the returned prompt is the accepted behavior. A non-plugin prompt
	// or unknown command is left untouched.
	headlessPrompt := resolveHeadlessPluginCommand(p.Prompt, env.Plugins, errOut)
	promptContent, err := ui.BuildUserContent(headlessPrompt)
	if err != nil {
		fmt.Fprintf(errOut, "pigo: %v\n", err)
		return 1
	}

	// Back the headless run with a session so its id appears in the first
	// stream-json event and the run can be resumed with --resume/--continue,
	// matching the interactive REPL and pi/Claude Code. A resumed session seeds
	// its prior messages ahead of the new prompt.
	priorMsgs, hs, err := openHeadlessSessionWithConfig(sessionOpenConfig{
		ResumeID:      p.ResumeID,
		SessionID:     p.SessionID,
		Name:          p.Name,
		Model:         p.Model,
		ProviderName:  env.ProviderName,
		Connection:    p.Connection,
		BaseURL:       p.BaseURL,
		Protocol:      p.Protocol,
		ThinkingLevel: string(thinking),
		SystemPrompt:  env.SysPrompt,
	})
	if err != nil {
		fmt.Fprintf(errOut, "pigo: %v\n", err)
		return 1
	}
	tracker := subagentstatus.New(hs.header.ID, hs.header.Cwd)
	defer tracker.Close()
	messages := append(priorMsgs, agentcore.UserMessage{RoleField: agentcore.RoleUser, Content: promptContent})
	agentCtx := &agentcore.AgentContext{
		SystemPrompt: hs.header.SystemPrompt,
		Messages:     messages,
		Tools:        env.Tools,
	}

	runCfg := run.NewConfig(p.Model, env.ProviderName, thinking, env.Provider, creds, run.ToolRegistry(env.Tools), run.RemindersForEnv(env.Tools, env.Memory), env.Schedule)
	if gate := env.DeliveryGate; gate != nil {
		tool, _ := runCfg.Batch.ToolExecutorConfig.Registry.Get("bash")
		_, allowed := tool.(*agenttool.BashTool)
		gate.BeginTask(ctx, hs.header.ID, p.Prompt, allowed && (p.Approve || run.Trusted(env.Cwd)))
		if hint := gate.ContractReminder(); hint != "" {
			runCfg.Reminders = runCfg.Reminders.Clone()
			runCfg.Reminders.Register(runtime.NewOneShotReminder("acceptance", hint))
		}
		runCfg.BeforeDelivery = func(ctx context.Context, _ *agentcore.AgentContext, _ bool) []agentcore.AgentMessage {
			return gate.Deliver(ctx, true)
		}
		runCfg.OnRunEnd = gate.EndRun
	}
	runCfg.SessionID = hs.header.ID
	runCfg.Subagents = tracker
	// Route auto-compaction checkpoints to the shared memory root so a rebuild can
	// recover the pre-watermark prefix (no-op when memory is disabled → empty root).
	runCfg.MemoryRoot = run.MemoryRoot(env.Tools, env.Memory)
	if p.ContextWindow > 0 {
		runCfg.ContextWindow = p.ContextWindow
	}
	if p.MaxOutputTokens > 0 || p.ServiceTier != "" {
		runCfg.Extra = make(map[string]any)
		if p.MaxOutputTokens > 0 {
			runCfg.Extra["max_tokens"] = p.MaxOutputTokens
		}
		if p.ServiceTier != "" {
			runCfg.Extra["service_tier"] = p.ServiceTier
		}
	}

	// Wire hooks uniformly with every other driver (#425): resolve the trust-gated
	// hook set, install the tool-execution + Stop seams, dispatch SessionStart, and
	// chain the SessionEnd/PreCompact observer onto the plugin event notifier. A
	// malformed hook layer is a config error (exit 2), matching thinking-level.
	source := "startup"
	if p.ResumeID != "" {
		source = "resume"
	}
	set, herr := run.ResolveHookSet(env.Cwd, run.Trusted(env.Cwd))
	if herr != nil {
		fmt.Fprintf(errOut, "pigo: %v\n", herr)
		return 2
	}
	transcriptPath, _ := hs.store.Path(hs.header.ID)
	hookDeps := run.HookDeps{SessionID: hs.header.ID, ProjectDir: env.Cwd, TranscriptPath: transcriptPath, WarnLog: errOut}
	// Deliver agent lifecycle events to any subscribed plugin (US-017, #133).
	// NewEventNotifier returns nil when no plugin subscribes, so the base handler
	// stays nil in the common no-plugin case.
	var baseOnEvent func(agentcore.AgentEvent)
	if n := plugin.NewEventNotifier(env.Plugins, errOut); n != nil {
		baseOnEvent = n.Handle
	}
	d, onEvent := run.InstallDriverHooks(ctx, &runCfg, set, hookDeps, source, baseOnEvent)
	// Model-backed hooks (type "prompt"/"agent") evaluate against the same live
	// model the headless run uses. InstallModelEvaluator is a no-op for a nil
	// dispatcher, so the no-hooks path stays unwired.
	run.InstallModelEvaluator(d, func() run.HookModelSettings {
		return run.HookModelSettings{
			Model:           p.Model,
			ProviderName:    env.ProviderName,
			Provider:        env.Provider,
			GetAPIKey:       creds.GetAPIKey,
			MaxOutputTokens: p.MaxOutputTokens,
			ServiceTier:     p.ServiceTier,
			ProjectDir:      env.Cwd,
			Tools:           env.Tools,
			Registry:        run.ToolRegistry(env.Tools),
		}
	})
	// UserPromptSubmit runs before the prompt is handed to the loop: a block aborts
	// the headless run non-zero; additionalContext is injected into this run only.
	if d != nil {
		if block, reason := run.DispatchUserPromptSubmit(ctx, d, &runCfg, hookDeps, headlessPrompt); block {
			fmt.Fprintf(errOut, "pigo: prompt blocked by hook: %s\n", reason)
			return 1
		}
	}

	cfg := runtime.HeadlessConfig{
		Mode: p.Mode,
		Out:  out,
		Run:  runCfg,
	}
	cfg.OnEvent = onEvent
	// Program status is terminal metadata for the one-shot text path only.
	// Never emit it for stream-json, pipes, files, or tests.
	var status *programstatus.Reporter
	if p.Mode == runtime.PrintMode {
		status = programstatus.NewWriter(out)
		status.Working("Thinking")
		if status.Enabled() {
			prev := cfg.OnEvent
			cfg.OnEvent = func(ev agentcore.AgentEvent) {
				switch e := ev.(type) {
				case agentcore.ToolExecutionStartEvent:
					status.Working("Running " + e.ToolName)
				case agentcore.CompactionStartEvent:
					status.Working("Compacting conversation")
				case agentcore.CompactionEvent:
					if e.ErrorMessage == "" {
						status.Working("Thinking")
					}
				}
				if prev != nil {
					prev(ev)
				}
			}
		}
	}
	runErr := runtime.RunHeadless(ctx, agentCtx, cfg)
	// Persist the run's messages regardless of run outcome so a partial run is
	// still resumable; a persistence failure is reported but does not mask a run
	// error.
	if perr := hs.persist(agentCtx); perr != nil {
		fmt.Fprintf(errOut, "pigo: warning: could not persist session %s: %v\n", hs.header.ID, perr)
	}
	if runErr != nil {
		if status != nil {
			if ctx.Err() != nil {
				status.Idle("Interrupted")
			} else {
				status.Error(statusErrorReason(runErr))
			}
		}
		fmt.Fprintf(errOut, "pigo: %v\n", runErr)
		return 1
	}
	status.Done("Response ready")
	return 0
}

func statusErrorReason(err error) string {
	var failed *runtime.ErrRunFailed
	if errors.As(err, &failed) && failed.Reason != "" {
		return failed.Reason
	}
	return err.Error()
}

// resolveHeadlessPluginCommand gives the headless / print path best-effort
// support for plugin slash commands. When prompt is a "/cmd ..." naming a
// plugin command (from mgr.Commands()), it invokes the command, prints each
// returned notification to notifyOut, and returns the command's returned Prompt
// as the run's prompt. If the command returns no prompt, the raw argument text
// is used instead (so a bare "/cmd" with only notifications still runs
// something sensible rather than an empty prompt). Any other input — a
// non-command, an unknown command, or a call error — leaves prompt unchanged so
// the normal headless run proceeds. mgr may be nil (no plugins).
//
// Headless has no turn-injection loop, so "inject the returned prompt" degrades
// to "use the returned prompt for this run", which the acceptance criteria
// permit.
func resolveHeadlessPluginCommand(prompt string, mgr *plugin.Manager, notifyOut io.Writer) string {
	if mgr == nil || !strings.HasPrefix(strings.TrimLeft(prompt, " \t"), "/") {
		return prompt
	}
	trimmed := strings.TrimLeft(prompt, " \t")[1:]
	name := trimmed
	args := ""
	if i := strings.IndexAny(trimmed, " \t"); i >= 0 {
		name = trimmed[:i]
		args = strings.TrimSpace(trimmed[i+1:])
	}
	for _, pc := range mgr.Commands() {
		if pc.Spec.Name != name {
			continue
		}
		// Encode the raw arg text as a JSON string (never null), matching the
		// host's CommandCallParams.Args contract.
		raw, _ := json.Marshal(args)
		res, err := pc.Plugin.CallCommand(context.Background(), name, json.RawMessage(raw))
		if err != nil {
			fmt.Fprintf(notifyOut, "pigo: plugin command %q failed: %v\n", name, err)
			return prompt
		}
		for _, n := range res.Notifications {
			if n.Type != "" {
				fmt.Fprintf(notifyOut, "[%s] %s\n", n.Type, n.Message)
			} else {
				fmt.Fprintln(notifyOut, n.Message)
			}
		}
		if res.Prompt != "" {
			return res.Prompt
		}
		return args
	}
	return prompt
}

// ParseOutputMode maps the --output-format flag onto a HeadlessMode, erroring on
// an unknown value.
func ParseOutputMode(outputFmt string) (runtime.HeadlessMode, error) {
	switch outputFmt {
	case "text", "":
		return runtime.PrintMode, nil
	case "stream-json":
		return runtime.StreamJSONMode, nil
	default:
		return 0, fmt.Errorf("unknown --output-format %q (want text|stream-json)", outputFmt)
	}
}
