// This file binds the full-screen TUI to the real agent run seam and the local
// session store (US-009, FR-16/17). It is the TUI counterpart to the REPL's
// replDeps + streamRun + cli.PersistTurn plumbing (internal/cli/repl): it
// assembles an AgentContext + RunConfig from the model's Options, feeds them to
// the event bridge (bridge.go's startRun → runtime.StartRun/DrainStream), and
// persists the growing conversation to ~/.pigo/sessions after each turn.
//
// It deliberately imports the SHARED lower-level packages the REPL also uses
// (session, runtime, provider, cli, cli/run, cli/headless, cli/ui) rather than
// the repl package itself, so the two entry paths share one store and one
// run-config shape without an import cycle (repl and tui are siblings; prompts
// imports tui, so tui must not reach back into repl/prompts).
package tui

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/agenttool"
	"github.com/smallnest/pigo/internal/cli"
	"github.com/smallnest/pigo/internal/cli/btw"
	"github.com/smallnest/pigo/internal/cli/goal"
	"github.com/smallnest/pigo/internal/cli/headless"
	"github.com/smallnest/pigo/internal/cli/run"
	"github.com/smallnest/pigo/internal/cli/ui"
	"github.com/smallnest/pigo/internal/compaction"
	"github.com/smallnest/pigo/internal/hooks"
	"github.com/smallnest/pigo/internal/memory"
	"github.com/smallnest/pigo/internal/plugin"
	"github.com/smallnest/pigo/internal/predict"
	"github.com/smallnest/pigo/internal/programstatus"
	"github.com/smallnest/pigo/internal/provider"
	"github.com/smallnest/pigo/internal/recap"
	"github.com/smallnest/pigo/internal/review"
	"github.com/smallnest/pigo/internal/runtime"
	"github.com/smallnest/pigo/internal/session"
	"github.com/smallnest/pigo/internal/subagentstatus"
	"github.com/smallnest/pigo/internal/swarm"
	"github.com/smallnest/pigo/internal/trust"
)

// runSession holds the assembled per-session state for a TUI run: the persisted
// store + header, the growing conversation context, the live (mutable) run
// config, and the tool/credential collaborators. It mirrors the subset of
// repl.replDeps the TUI needs, and owns the same session-tree cursor bookkeeping
// (curLeaf / persisted) so each turn is persisted as a branch rather than a
// flattening rewrite.
type runSession struct {
	store     *session.Store
	header    session.SessionHeader
	agentCtx  *agentcore.AgentContext
	live      *cli.LiveConfig
	reg       *agenttool.ToolRegistry
	reminders *runtime.ReminderRegistry
	schedule  *agenttool.Schedule
	swarmMgr  *swarm.Manager
	creds     *provider.CredentialStore
	// subagentTracker publishes the session's sub-agent status snapshot for
	// external consumers (see internal/subagentstatus).
	subagentTracker *subagentstatus.Tracker
	// plugins is the loaded plugin manager; each run installs a ui/ask handler
	// bound to that run's message channel so plugin tools can prompt the user.
	plugins *plugin.Manager

	// cwd is the directory pigo was launched in, captured once at session
	// assembly. It is the trust key and the /status environment display.
	cwd string
	// trust persists project-trust decisions (US-018, #134). It is nil when
	// trust is disabled (store could not be loaded / no cwd); when nil /status
	// reports "disabled" and the trust-gated hook layer is skipped.
	trust *trust.Manager
	// slash is the shared slash-command registry the TUI consults exactly as the
	// REPL does. It is assembled per-session against the live config (withSession
	// rebinds the model's registry to this one) so /model switches reach it.
	slash *runtime.SlashRegistry
	// telemetry holds the retained per-run telemetry events (US-001, #291) and
	// the cumulative accumulator that sums metrics across all runs in the
	// session. The run loop folds each run's TelemetryEvent into it; /status
	// reads it back through the Host contract.
	telemetry *cli.TelemetryHolder

	// memoryRoot is the persistent-memory Store root (empty when memory is
	// disabled). It routes auto-compaction checkpoints and /rebuild recovery to
	// <memoryRoot>/sessions/<id>/, the canonical checkpoint location.
	memoryRoot string
	// memstore is the live persistent-memory Store (nil when memory is disabled).
	// It lets /memory inspect entry counts without re-opening the database.
	memstore *memory.Store

	// dispatcher is the session's hook dispatcher, nil when no hooks are
	// configured (FR-18). hookDeps carries the session id / project dir stamped
	// onto every HookInput and hook process environment.
	dispatcher *hooks.Dispatcher
	hookDeps   run.HookDeps
	// onEvent is the observer chain delivered to every run: the plugin notifier
	// (US-017) with the SessionEnd/PreCompact hook notifier chained after it.
	onEvent func(agentcore.AgentEvent)
	// pluginOnEvent is the plugin-only part of onEvent, retained so a session
	// switch can rebuild the chain with a new hook notifier bound to the new
	// session id and transcript path.
	pluginOnEvent func(agentcore.AgentEvent)

	// curLeaf is the id of the on-disk entry the next turn descends from; persisted
	// is the number of agentCtx.Messages already written. persist() appends only
	// Messages[persisted:] as a branch from curLeaf (see cli.PersistTurn).
	curLeaf   string
	persisted int

	// compacted is set when the run loop compacted the context (CompactionEvent):
	// compaction rewrites Messages into a summary + recent tail, which both shrinks
	// the slice below persisted (so an incremental Messages[persisted:] would panic)
	// and invalidates the branch prefix. persist() honors this by re-saving the
	// flattened context linearly and resetting the branch cursor, then clears it.
	compacted bool

	// cancelRun cancels the in-flight run's context; startRun sets it and the
	// two-stage interrupt (Model.interruptFn → interrupt) calls it. It is nil
	// before the first run and after a run is cancelled.
	cancelRun context.CancelFunc

	// lastBtw is the /btw side thread's context from this process and
	// lastBtwBase the background-message index it diverged from. Both stay in
	// memory only so bare /btw replays the latest side Q&A without polluting the
	// main conversation or disk transcript.
	lastBtw     *agentcore.AgentContext
	lastBtwBase int
	// idleMsgs holds a shallow copy of agentCtx.Messages captured whenever no
	// main run is in flight, so /btw can safely read background context even
	// while a main run is actively mutating agentCtx.Messages.
	idleMsgs agentcore.MessageList

	// remote owns the running remote-control server+bridge (remotecontrol.go),
	// nil when /remote-control is off. buildConfig reads it to install the remote
	// confirm seam so risky tool calls route to the paired browser while connected.
	remote *remoteSession

	// steer holds mid-run /steer directives drained by the loop's steering and
	// follow-up seams without interrupting the active run.
	steer *runtime.SteeringQueue

	// plan tracks read-only Plan Mode state for /plan and Shift+Tab toggling.
	plan *runtime.PlanState

	// goal holds the session's autonomous-goal state for /goal.
	goal *agenttool.GoalState

	// gate automatically verifies changed Go packages before a run settles.
	gate *review.DeliveryGate
}

// newRunSession assembles the run session from the resolved Options, opening the
// shared ~/.pigo/sessions store. When Options carries a ResumeID it loads that
// session's entries and rebuilds the context (the returned history seeds the
// replayed transcript); otherwise it starts a fresh session with a new header.
// It is the production entry; newRunSessionWithStore holds the store-agnostic
// core so tests can drive it against a temp-dir store.
func newRunSession(opts Options) (*runSession, []agentcore.Message, error) {
	store, err := headless.SessionStore()
	if err != nil {
		return nil, nil, err
	}
	return newRunSessionWithStore(store, opts)
}

// newRunSessionWithStore is the store-agnostic core of newRunSession: given an
// already-opened store it resolves resume-vs-fresh, builds the live config and
// collaborators, and returns the session plus the resumed history (nil for a
// fresh session).
func newRunSessionWithStore(store *session.Store, opts Options) (*runSession, []agentcore.Message, error) {
	creds := provider.NewCredentialStore(nil)
	creds.SetOverride(opts.ProviderName, opts.APIKey)

	// cwd is the launch directory, captured once: it stamps fresh sessions, is
	// the trust key, and feeds /status's environment section and the hook layer.
	cwd, _ := os.Getwd()

	now := time.Now().UTC()
	var (
		agentCtx *agentcore.AgentContext
		header   session.SessionHeader
		history  []agentcore.Message
		curLeaf  string
	)
	if opts.ResumeID != "" && opts.SessionID != "" {
		return nil, nil, fmt.Errorf("--session-id cannot be combined with --resume")
	}
	if opts.ResumeID != "" {
		res, err := store.LoadResumed(opts.ResumeID)
		if err != nil {
			return nil, nil, err
		}
		header = res.Header
		if opts.Name != "" && opts.Name != header.Name {
			renamed, rerr := store.Rename(header.ID, opts.Name)
			if rerr != nil {
				return nil, nil, rerr
			}
			header = renamed
		}
		curLeaf = res.LeafID
		sysPrompt := header.SystemPrompt
		if sysPrompt == "" {
			sysPrompt = opts.SysPrompt
		}
		agentCtx = &agentcore.AgentContext{SystemPrompt: sysPrompt, Messages: res.Messages, Tools: opts.Tools}
		history = res.Messages
	} else {
		agentCtx = &agentcore.AgentContext{SystemPrompt: opts.SysPrompt, Tools: opts.Tools}
		// Stamp the launch directory onto a fresh session (#526/#524) so the
		// session is attributed to a project and a later /dream pass can distill it
		// under the right scope, mirroring headless/REPL. An unresolvable cwd
		// yields "" (session stays unattributed) rather than aborting.
		id, err := store.NewSessionID(opts.SessionID, now)
		if err != nil {
			return nil, nil, err
		}
		header = session.SessionHeader{
			ID:            id,
			CreatedAt:     now,
			UpdatedAt:     now,
			Name:          strings.TrimSpace(opts.Name),
			Model:         opts.Model,
			Provider:      opts.ProviderName,
			Connection:    opts.Connection,
			BaseURL:       opts.BaseURL,
			Protocol:      opts.Protocol,
			ThinkingLevel: string(opts.ThinkingLevel),
			SystemPrompt:  opts.SysPrompt,
			Cwd:           cwd,
		}
	}

	live := &cli.LiveConfig{
		Model:         opts.Model,
		ProviderName:  opts.ProviderName,
		Provider:      opts.Provider,
		Connection:    opts.Connection,
		BaseURL:       opts.BaseURL,
		Protocol:      opts.Protocol,
		ThinkingLevel: opts.ThinkingLevel,
		ConfigPath:    defaultConfigPath(),
		ContextWindow: func() int {
			if opts.ContextWindow > 0 {
				return opts.ContextWindow
			}
			return cli.DefaultContextWindow
		}(),
		MaxOutputTokens: opts.MaxOutputTokens,
		ServiceTier:     opts.ServiceTier,
	}
	if opts.ResumeID != "" {
		cli.ApplySessionDefaults(live, header)
		creds.SetOverride(live.ProviderName, opts.APIKey)
	}
	if opts.SubagentResolver != nil {
		cli.BindLiveResolver(opts.SubagentResolver, live, creds)
	} else {
		cli.BindLiveSubagents(opts.Tools, live, creds)
	}

	// Project trust (US-018, #134): load the persisted trust store for the
	// launch directory, mirroring the REPL. A load failure (or an unresolvable
	// cwd) is non-fatal: trust is disabled (mgr stays nil) and the TUI still
	// runs — the store is surfaced rather than silently overwritten.
	mgr, mgrErr := trust.NewManager(trust.DefaultPath())
	if mgrErr != nil {
		fmt.Fprintf(os.Stderr, "pigo: trust store unavailable, trust disabled: %v\n", mgrErr)
		mgr = nil
	}
	if cwd == "" && mgr != nil {
		fmt.Fprintf(os.Stderr, "pigo: cannot resolve working directory, trust disabled\n")
		mgr = nil
	}
	if opts.Approve && mgr != nil {
		mgr.SetSessionTrust(cwd)
	}

	swarmMgr := run.SwarmFromTools(opts.Tools)
	if swarmMgr == nil {
		swarmMgr = opts.Swarm
	}
	memstore := opts.Memory
	if memstore == nil {
		memstore = run.MemoryStoreFromTools(opts.Tools)
	}
	s := &runSession{
		store:           store,
		header:          header,
		agentCtx:        agentCtx,
		live:            live,
		reg:             run.ToolRegistry(opts.Tools),
		reminders:       run.RemindersForEnv(opts.Tools, opts.Memory),
		schedule:        agenttool.ScheduleFromTools(opts.Tools),
		swarmMgr:        swarmMgr,
		creds:           creds,
		subagentTracker: subagentstatus.New(header.ID, cwd),
		plugins:         opts.Plugins,
		cwd:             cwd,
		trust:           mgr,
		slash:           newSlashRegistry(opts, live),
		telemetry:       cli.NewTelemetryHolder(),
		curLeaf:         curLeaf,
		persisted:       len(history),
		memoryRoot:      run.MemoryRoot(opts.Tools, opts.Memory),
		memstore:        memstore,
		steer:           runtime.NewSteeringQueue(),
		plan:            runtime.NewPlanState(),
		goal:            agenttool.NewGoalState(),
		gate:            opts.DeliveryGate,
	}
	// /trust is a per-session command (its closure captures mgr + cwd), so it is
	// registered here rather than in newSlashRegistry. A nil mgr is a no-op.
	s.syncIdleMessages()
	trust.RegisterCommand(s.slash, mgr, cwd)
	run.RegisterHooksCommand(s.slash, cwd, mgr != nil && mgr.IsTrusted(cwd))

	// Wire hooks uniformly with every other driver (#425): resolve the trust-gated
	// hook set, build the dispatcher, dispatch SessionStart once, and compose the
	// SessionEnd/PreCompact observer with the plugin notifier. Trust is granted by
	// --approve (Options.Approve) or the shared trust store; project-layer hooks
	// only apply when trusted (FR-14). A malformed hook layer disables hooks with a
	// warning rather than failing the TUI launch.
	transcriptPath, _ := store.Path(header.ID)
	s.hookDeps = run.HookDeps{SessionID: header.ID, ProjectDir: cwd, TranscriptPath: transcriptPath, WarnLog: os.Stderr}
	trusted := mgr != nil && mgr.IsTrusted(cwd)
	var baseOnEvent func(agentcore.AgentEvent)
	if n := plugin.NewEventNotifier(opts.Plugins, os.Stderr); n != nil {
		baseOnEvent = n.Handle
	}
	s.pluginOnEvent = baseOnEvent
	if set, err := run.ResolveHookSet(cwd, trusted); err != nil {
		fmt.Fprintf(os.Stderr, "pigo: hooks disabled: %v\n", err)
		s.onEvent = baseOnEvent
	} else if d := run.BuildDispatcher(set, s.hookDeps); d != nil {
		s.dispatcher = d
		run.InstallModelEvaluator(d, cli.HookModelSettings(s.live, s.creds, s.reg, cwd))
		if s.reminders == nil {
			s.reminders = runtime.NewReminderRegistry()
		}
		ssCfg := runtime.RunConfig{Reminders: s.reminders}
		run.DispatchSessionStart(context.Background(), d, &ssCfg, s.hookDeps, sessionStartSource(opts))
		s.reminders = ssCfg.Reminders
		n := hooks.NewHookNotifier(d, s.hookDeps.SessionID, s.hookDeps.ProjectDir, s.hookDeps.TranscriptPath)
		s.onEvent = chainTUIEvent(baseOnEvent, n.Handle)
	} else {
		s.onEvent = baseOnEvent
	}
	return s, history, nil
}

// bindHookSession rebinds the hook deps and event observer chain to a session
// after a switch, so later runs carry the new session id and transcript path.
func (s *runSession) bindHookSession(id string) {
	s.subagentTracker.SetSession(id)
	s.hookDeps.SessionID = id
	if p, err := s.store.Path(id); err == nil {
		s.hookDeps.TranscriptPath = p
	} else {
		s.hookDeps.TranscriptPath = ""
	}
	if s.dispatcher != nil {
		n := hooks.NewHookNotifier(s.dispatcher, s.hookDeps.SessionID, s.hookDeps.ProjectDir, s.hookDeps.TranscriptPath)
		s.onEvent = chainTUIEvent(s.pluginOnEvent, n.Handle)
	} else {
		s.onEvent = s.pluginOnEvent
	}
}

// switchResumed swaps the run session onto an already-loaded resumed state,
// updating header, context, active leaf, runtime config, hook binding, and
// per-session telemetry. It returns an error without mutating state if the
// restored runtime config cannot be resolved.
func (s *runSession) switchResumed(res session.Resumed) error {
	if err := cli.RestoreSessionRuntime(s.live, res.Header, nil); err != nil {
		return err
	}
	s.header = res.Header
	s.agentCtx.Messages = res.Messages
	if res.Header.SystemPrompt != "" {
		s.agentCtx.SystemPrompt = res.Header.SystemPrompt
	}
	s.curLeaf = res.LeafID
	s.persisted = len(res.Messages)
	s.compacted = false
	s.bindHookSession(res.Header.ID)
	s.lastBtw = nil
	s.lastBtwBase = 0
	s.syncIdleMessages()
	if s.steer != nil {
		s.steer.Clear()
	}
	if s.plan != nil {
		s.plan.Clear()
	}
	if s.goal != nil {
		s.goal.Clear()
	}
	if s.telemetry != nil {
		s.telemetry.Reset()
	}
	return nil
}

// sessionStartSource maps the resolved run options to the SessionStart source
// tag: "resume" when continuing an existing session, "startup" otherwise.
func sessionStartSource(opts Options) string {
	if opts.ResumeID != "" {
		return "resume"
	}
	return "startup"
}

// chainTUIEvent composes the plugin notifier with the hook notifier into one
// observer; a nil operand is identity.
func chainTUIEvent(prev, next func(agentcore.AgentEvent)) func(agentcore.AgentEvent) {
	if prev == nil {
		return next
	}
	if next == nil {
		return prev
	}
	return func(ev agentcore.AgentEvent) {
		prev(ev)
		next(ev)
	}
}

// buildConfig assembles the RunConfig for one turn from the live config and
// collaborators. It replicates repl.streamRun's assembly (same LoopConfig fields,
// tool registry and reminders), with a TUI trust gate instead of the REPL's
// stdin confirmation prompt: trusted directories allow side-effect tools,
// paired remote control can confirm in the browser, and otherwise the call is
// blocked with a /trust hint. The stream fn is derived from the live provider
// and the API key resolved through the credential store, exactly as the REPL does.
func (s *runSession) buildConfig() runtime.RunConfig {
	return s.buildConfigWithChan(nil)
}

func (s *runSession) buildConfigWithChan(ch chan tea.Msg) runtime.RunConfig {
	cfg := runtime.RunConfig{
		LoopConfig: runtime.LoopConfig{
			Model:         s.live.Model,
			Provider:      s.live.ProviderName,
			ThinkingLevel: s.live.ThinkingLevel,
			Stream:        provider.StreamFnFromProvider(s.live.Provider),
			GetAPIKey:     s.creds.GetAPIKey,
			ContextWindow: s.live.ContextWindow,
			Compaction:    compaction.DefaultCompactionSettings,
		},
		Batch: agenttool.BatchConfig{
			ToolExecutorConfig: agenttool.ToolExecutorConfig{
				Registry: s.reg,
			},
		},
		Reminders:  s.reminders,
		SessionID:  s.header.ID,
		Subagents:  s.subagentTracker,
		MemoryRoot: s.memoryRoot,
	}
	if s.live.MaxOutputTokens > 0 || s.live.ServiceTier != "" {
		cfg.Extra = make(map[string]any)
		if s.live.MaxOutputTokens > 0 {
			cfg.Extra["max_tokens"] = s.live.MaxOutputTokens
		}
		if s.live.ServiceTier != "" {
			cfg.Extra["service_tier"] = s.live.ServiceTier
		}
	}
	// Per-turn wiring of the tool-execution + Stop seams; nil dispatcher is a
	// no-op so the hot path pays nothing when no hooks are configured (FR-18).
	if s.dispatcher != nil {
		run.InstallSeams(&cfg, s.dispatcher, s.hookDeps)
	}
	// Due session-local reminders ride the follow-up seam (issue #565); a nil
	// scheduler (no schedule_* tools) leaves the seam unwired.
	if s.schedule != nil {
		cfg.GetFollowUpMessages = s.schedule.FollowUpMessages
	}
	// Mid-run /steer directives drain at turn boundaries (after tool execution)
	// and fall through to GetFollowUpMessages for tool-free turns so guidance is
	// not dropped. Chained after s.schedule so due reminders are preserved.
	s.wireSteering(&cfg, ch)
	// The trust gate runs before hook seams so an untrusted cwd cannot bypass
	// confirmation through a project hook.
	if s.trust != nil {
		cfg.Batch.ToolExecutorConfig.BeforeToolCall = run.ChainBeforeToolCall(
			toolTrustSeam(s.remote, s.trust, s.cwd),
			cfg.Batch.ToolExecutorConfig.BeforeToolCall,
		)
	}
	// Plan Mode enforces read-only exploration structurally at both tool
	// advertisement (TransformTools) and execution (BeforeToolCall), and injects
	// the ephemeral PlanReminderProvider without mutating s.reminders.
	if s.plan != nil && s.plan.Active() {
		transform, planReg := run.PlanModeTools(s.cwd, s.agentCtx.Tools)
		cfg.TransformTools = transform
		if planReg != nil {
			cfg.Batch.ToolExecutorConfig.Registry = planReg
		}
		planReminders := cfg.Reminders.Clone()
		planReminders.Register(&runtime.PlanReminderProvider{State: s.plan})
		cfg.Reminders = planReminders
		cfg.Batch.ToolExecutorConfig.BeforeToolCall = run.ChainBeforeToolCall(
			runtime.PlanBeforeToolCall(s.plan),
			cfg.Batch.ToolExecutorConfig.BeforeToolCall,
		)
	} else if s.gate != nil {
		prevFollowUp := cfg.GetFollowUpMessages
		cfg.GetFollowUpMessages = func(ctx context.Context, agentCtx *agentcore.AgentContext) []agentcore.AgentMessage {
			if prevFollowUp != nil {
				if msgs := prevFollowUp(ctx, agentCtx); len(msgs) > 0 {
					return msgs
				}
			}
			return s.gate.FollowUpMessages(ctx, agentCtx)
		}
	}
	return cfg
}

// ensureSwarmTool attaches the swarm coordinator tool on demand when /swarm
// launches under a tool_profile preset that omits swarm from normal turns.
func (s *runSession) ensureSwarmTool() {
	if s == nil || s.swarmMgr == nil || s.agentCtx == nil {
		return
	}
	if updated, added := run.EnsureSwarmTool(s.agentCtx.Tools, s.swarmMgr); added {
		s.agentCtx.Tools = updated
		if s.reg != nil {
			_ = s.reg.Register(s.swarmMgr.Tool())
		}
	}
}

// wireSteering installs the session's SteeringQueue on cfg's steering and
// follow-up seams. When ch is non-nil, draining emits steerAppliedMsg so the
// TUI refreshes its transcript and spinner badge.
func (s *runSession) wireSteering(cfg *runtime.RunConfig, ch chan tea.Msg) {
	if s.steer == nil {
		return
	}
	drain := func(ctx context.Context) []agentcore.AgentMessage {
		items := s.steer.DrainItems(ctx)
		if len(items) == 0 {
			return nil
		}
		if ch != nil {
			select {
			case ch <- steerAppliedMsg{count: len(items)}:
			case <-ctx.Done():
			}
		}
		return []agentcore.AgentMessage{
			agentcore.UserMessage{
				RoleField: agentcore.RoleUser,
				Content:   agentcore.ContentList{agentcore.NewTextContent(runtime.FormatSteeringPrompts(items))},
			},
		}
	}
	cfg.GetSteeringMessages = drain
	prevFollowUp := cfg.GetFollowUpMessages
	cfg.GetFollowUpMessages = func(ctx context.Context, agentCtx *agentcore.AgentContext) []agentcore.AgentMessage {
		if msgs := drain(ctx); len(msgs) > 0 {
			return msgs
		}
		if prevFollowUp != nil {
			return prevFollowUp(ctx, agentCtx)
		}
		return nil
	}
}

// compactDoneMsg reports the outcome of a manual /compact to the model: summary
// is the status line to show in the transcript, err is set when the compaction
// failed (the context is then left unchanged).
type compactDoneMsg struct {
	summary string
	err     error
}

// compactCmd runs a manual /compact off the tea loop (summarization is an LLM
// call, so it must not block the UI goroutine) and yields a compactDoneMsg the
// model folds into the transcript. It mirrors the REPL's runManualCompact.
func (s *runSession) compactCmd() tea.Cmd {
	return func() tea.Msg {
		summary, err := s.compact()
		return compactDoneMsg{summary: summary, err: err}
	}
}

// compact summarizes the live context on an explicit /compact request: it runs
// the summarization stream, replaces the context with the summary + retained
// tail, and reports the before/after token counts. A failure is non-fatal — the
// original context is kept unchanged. Like rebuild, it flags compacted so
// persist() re-saves the flattened context linearly and resets the branch
// cursor. It mirrors the REPL's runManualCompact.
func (s *runSession) compact() (string, error) {
	msgs := s.agentCtx.Messages
	before := compaction.EstimateContextTokens(msgs).Tokens
	live := *s.live
	stream := provider.StreamFnFromProvider(live.Provider)
	model := provider.Model{Provider: live.ProviderName, ID: live.Model, ContextWindow: live.ContextWindow}
	// Resolve the API key like a normal turn so summarization authenticates
	// against auth-requiring providers.
	scfg := provider.StreamConfig{}
	if s.creds != nil {
		scfg.APIKey = s.creds.GetAPIKey(context.Background(), live.ProviderName)
	}
	res, err := compaction.Compact(context.Background(), stream, model, msgs,
		compaction.DefaultCompactionSettings, -1, nil, "", scfg)
	if err != nil {
		return "", err
	}
	if res == nil {
		return fmt.Sprintf("nothing to compact (%d tokens, %d messages)", before, len(msgs)), nil
	}
	rebuilt := res.RebuildContext(msgs, time.Now().UnixMilli())
	s.agentCtx.Messages = rebuilt
	s.compacted = true
	after := compaction.EstimateContextTokens(rebuilt).Tokens
	summarized := len(msgs) - (len(rebuilt) - 1)
	return fmt.Sprintf("compacted: %d → %d tokens, summarized %d messages, kept %d",
		before, after, summarized, len(rebuilt)-1), nil
}

// rebuildDoneMsg reports the outcome of a manual /rebuild to the model: summary
// is the status line to show in the transcript, err is set when the rebuild
// failed (the context is then left unchanged).
type rebuildDoneMsg struct {
	summary string
	err     error
}

// rebuildCmd runs a context rebuild off the tea loop (the no-checkpoint fallback
// makes a summarization LLM call, so it must not block the UI goroutine) and
// yields a rebuildDoneMsg the model folds into the transcript. It mirrors the
// REPL's runManualRebuild.
func (s *runSession) rebuildCmd() tea.Cmd {
	return func() tea.Msg {
		summary, err := s.rebuild()
		return rebuildDoneMsg{summary: summary, err: err}
	}
}

// recapCmd snapshots the live request settings and conversation on the tea
// goroutine, then runs one isolated recap request off the UI goroutine. The
// snapshot keeps a concurrent /model switch or new turn from racing with it.
func (s *runSession) recapCmd(turns int, auto bool, reqSeq int) tea.Cmd {
	live := *s.live
	msgs := append(agentcore.MessageList(nil), s.agentCtx.Messages...)
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), recap.RequestTimeout)
		defer cancel()
		text, err := recap.Generate(ctx, cli.BuildRecapConfig(ctx, &live, s.creds), msgs)
		return recapDoneMsg{text: text, err: err, auto: auto, turns: turns, reqSeq: reqSeq}
	}
}

// predictPromptCmd snapshots the live request settings, conversation and
// historical-memory sources, then runs one isolated next-prompt prediction off
// the UI goroutine. The user's historical memory (durable user/feedback entries
// plus their own past prompts in this project) is collected inside the command
// so the prediction mirrors their tone; every source is optional and fail-open,
// so a missing memory store or session store just yields the plain prediction.
func (s *runSession) predictPromptCmd(seq int) tea.Cmd {
	live := *s.live
	msgs := append(agentcore.MessageList(nil), s.agentCtx.Messages...)
	store, cwd, sessionID, mem := s.store, s.cwd, s.header.ID, s.memstore
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), predict.RequestTimeout)
		defer cancel()
		cfg := cli.BuildPredictConfig(ctx, &live, s.creds)
		cfg.Style = predict.CollectStyle(ctx, cli.PredictStyleSources(mem, store, cwd, sessionID), msgs)
		text, err := predict.Generate(ctx, cfg, msgs)
		return predictionDoneMsg{text: text, err: err, seq: seq}
	}
}

// rebuild reconstructs the shared context from the session's persisted checkpoint
// (collapsing the pre-watermark prefix to the checkpoint summary and preserving
// the recent tail verbatim), falling back to lossy compaction when no checkpoint
// exists. It replaces agentCtx.Messages in place on success and flags compacted
// so persist() re-saves the flattened context linearly (as after a /compact).
func (s *runSession) rebuild() (string, error) {
	msgs := s.agentCtx.Messages
	before := compaction.EstimateContextTokens(msgs).Tokens
	// Checkpoints live under <memoryRoot>/sessions/<id>/; recover from the same
	// root the loop writes to. Empty when memory is disabled — RebuildFromCheckpoint
	// then falls back to lossy compaction.
	memoryRoot := s.memoryRoot
	cfg := s.buildConfig()
	res, err := runtime.RebuildFromCheckpoint(context.Background(), msgs, s.header.ID, memoryRoot, &cfg, nil)
	if err != nil {
		return "", err
	}
	if res.NoOp {
		return fmt.Sprintf("nothing to rebuild (%d tokens, %d messages)", before, len(msgs)), nil
	}
	s.agentCtx.Messages = res.Messages
	s.compacted = true
	source := "checkpoint"
	if !res.FromCheckpoint {
		source = "compaction (no checkpoint)"
	}
	return fmt.Sprintf("context rebuilt from %s: %d → %d tokens, collapsed %d messages, kept %d",
		source, res.TokensBefore, res.TokensAfter, res.SummarizedCount, res.KeptCount), nil
}

// syncIdleMessages snapshots the current main conversation slice header while
// no run goroutine is writing agentCtx.Messages.
func (s *runSession) syncIdleMessages() {
	if s == nil || s.agentCtx == nil {
		return
	}
	msgs := make(agentcore.MessageList, len(s.agentCtx.Messages))
	copy(msgs, s.agentCtx.Messages)
	s.idleMsgs = msgs
}

// btwDoneMsg carries the completed outcome of a TUI /btw side question back to
// Model.Update without touching the main conversation or persisted session.
type btwDoneMsg struct {
	seq      uint64
	question string
	answer   string
	warning  string
	err      error
	side     *agentcore.AgentContext
	base     int
}

// btwCmd executes a single throwaway /btw question off the tea goroutine. It
// snapshots background messages (from idleMsgs when a main run is active so it
// never races agentCtx.Messages), resolves btw.json overrides via the shared
// btw package, and leaves the main context and disk store untouched.
func (s *runSession) btwCmd(question string, mainRunning bool, seq uint64) tea.Cmd {
	var warnBuf bytes.Buffer
	settings := btw.ResolveBtwSettings(&warnBuf, s)
	warning := strings.TrimSpace(warnBuf.String())

	srcMsgs := s.agentCtx.Messages
	if mainRunning {
		srcMsgs = s.idleMsgs
	}
	msgs := make(agentcore.MessageList, len(srcMsgs))
	copy(msgs, srcMsgs)
	base := len(msgs)
	side := &agentcore.AgentContext{
		SystemPrompt: s.agentCtx.SystemPrompt,
		Messages:     msgs,
		Tools:        s.agentCtx.Tools,
	}

	ctxWindow := 0
	if s.live != nil {
		ctxWindow = s.live.ContextWindow
	}
	getAPIKey := s.creds.GetAPIKey
	reg := s.reg
	reminders := s.reminders
	trustMgr := s.trust
	remote := s.remote
	cwd := s.cwd
	dispatcher := s.dispatcher
	hookDeps := s.hookDeps

	return func() tea.Msg {
		content, err := ui.BuildUserContent(question)
		if err != nil {
			return btwDoneMsg{seq: seq, question: question, warning: warning, err: err}
		}
		side.Messages = append(side.Messages, agentcore.UserMessage{
			RoleField: agentcore.RoleUser,
			Content:   content,
		})

		cfg := runtime.RunConfig{
			LoopConfig: runtime.LoopConfig{
				Model:         settings.Model,
				Provider:      settings.ProviderName,
				ThinkingLevel: settings.ThinkingLevel,
				Stream:        provider.StreamFnFromProvider(settings.Provider),
				GetAPIKey:     getAPIKey,
				ContextWindow: ctxWindow,
				Compaction:    compaction.DefaultCompactionSettings,
			},
			Batch: agenttool.BatchConfig{
				ToolExecutorConfig: agenttool.ToolExecutorConfig{
					Registry: reg,
				},
			},
			Reminders: reminders,
		}
		if dispatcher != nil {
			run.InstallSeams(&cfg, dispatcher, hookDeps)
		}
		if trustMgr != nil {
			cfg.Batch.ToolExecutorConfig.BeforeToolCall = run.ChainBeforeToolCall(
				toolTrustSeam(remote, trustMgr, cwd),
				cfg.Batch.ToolExecutorConfig.BeforeToolCall,
			)
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stream := runtime.StartRun(ctx, side, cfg)
		var text strings.Builder
		var turnErr string
		lastMsg, runErr := runtime.DrainStream(ctx, stream, runtime.StreamHandler{
			OnText: func(delta string) {
				text.WriteString(delta)
			},
			OnTurnEnd: func(msg agentcore.AssistantMessage, _ []agentcore.ToolResultMessage) {
				if msg.StopReason == agentcore.StopReasonError && strings.TrimSpace(msg.ErrorMessage) != "" {
					turnErr = strings.TrimSpace(msg.ErrorMessage)
				}
				if text.Len() == 0 {
					if body := agentcore.ContentToText(msg.Content); body != "" {
						text.WriteString(body)
					}
				}
			},
		})
		if text.Len() == 0 && lastMsg != nil {
			text.WriteString(agentcore.ContentToText(lastMsg.Content))
		}
		if runErr == nil && turnErr != "" {
			runErr = fmt.Errorf("%s", turnErr)
		}
		return btwDoneMsg{
			seq:      seq,
			question: question,
			answer:   strings.TrimSpace(text.String()),
			warning:  warning,
			err:      runErr,
			side:     side,
			base:     base,
		}
	}
}

// startRun appends prompt to the growing context...
// freshly-built config to the event bridge (bridge.startRun → runtime.StartRun +
// DrainStream on a goroutine), returning the bridge channel and the first
// waitForEvent Cmd so Update can pump the run's events. The context grows in
// place (agentCtx is a pointer), so the next turn continues the conversation.
func (s *runSession) startRun(prompt string) (chan tea.Msg, tea.Cmd) {
	ch := newEventChan()
	content, err := ui.BuildUserContent(prompt)
	if err != nil {
		// A malformed image reference must not swallow the turn: fall back to the
		// raw prompt as plain text so the run still starts.
		content = agentcore.ContentList{agentcore.NewTextContent(prompt)}
	}
	// UserPromptSubmit runs before the prompt is committed to the context: a block
	// aborts the turn (emitting a runEndMsg carrying the reason) without leaving a
	// dangling user message; additionalContext is injected into this turn only.
	if s.dispatcher != nil {
		pc := runtime.RunConfig{Reminders: s.reminders}
		if block, reason := run.DispatchUserPromptSubmit(context.Background(), s.dispatcher, &pc, s.hookDeps, prompt); block {
			go func() { ch <- runEndMsg{err: fmt.Errorf("prompt blocked by hook: %s", reason)} }()
			return ch, waitForEvent(ch)
		}
		s.reminders = pc.Reminders
	}
	s.syncIdleMessages()
	s.agentCtx.Messages = append(s.agentCtx.Messages, agentcore.UserMessage{
		RoleField: agentcore.RoleUser,
		Content:   content,
	})
	// Use a cancellable context so the two-stage interrupt (FR-14) can stop this
	// run: cancelling propagates through StartRun/DrainStream, which then emits a
	// runEndMsg and the model returns to idle.
	s.subagentTracker.SetSession(s.header.ID)
	ctx, cancel := context.WithCancel(context.Background())
	s.cancelRun = cancel
	ctx = programstatus.WithReporter(ctx, programstatus.New(func(seq string) {
		ch <- statusSequenceMsg{sequence: seq}
	}))
	if s.gate != nil && (s.plan == nil || !s.plan.Active()) {
		s.gate.BeginRun(ctx)
		s.gate.SetOnNotice(func(msg string) {
			select {
			case ch <- gateNoticeMsg{text: msg}:
			case <-ctx.Done():
			}
		})
	}
	s.installPluginAsker(ctx, ch)
	return ch, startRunWithChan(ctx, ch, s.agentCtx, s.buildConfigWithChan(ch), s.onEvent)
}

// startGoalRun launches an autonomous /goal run with goal_complete/goal_blocked
// wired onto both tool execution and LLM schema advertisement, plus the
// Antigravity-style stop-hook continuation reminder. Mid-run /steer directives
// still drain ahead of goal continuation.
func (s *runSession) startGoalRun(prompt string) (chan tea.Msg, tea.Cmd) {
	ch := newEventChan()
	if s.plan != nil {
		s.plan.Exit()
	}
	s.syncIdleMessages()
	if strings.TrimSpace(prompt) != "" {
		s.agentCtx.Messages = append(s.agentCtx.Messages, agentcore.UserMessage{
			RoleField: agentcore.RoleUser,
			Content:   agentcore.ContentList{agentcore.NewTextContent(prompt)},
		})
	}
	s.subagentTracker.SetSession(s.header.ID)
	ctx, cancel := context.WithCancel(context.Background())
	s.cancelRun = cancel
	ctx = programstatus.WithReporter(ctx, programstatus.New(func(seq string) {
		ch <- statusSequenceMsg{sequence: seq}
	}))

	cfg := s.buildConfigWithChan(ch)
	drainSteer := cfg.GetSteeringMessages
	cfg.Batch.ToolExecutorConfig.Registry = goal.GoalToolRegistry(s.reg, s.goal)
	cfg.TransformTools = goal.GoalToolTransformer(s.goal)
	cfg.Reminders = goal.GoalReminders(cfg.Reminders, s.reg, s.goal)

	lastSeen := len(s.agentCtx.Messages)
	cfg.GetFollowUpMessages = func(ctx context.Context, agentCtx *agentcore.AgentContext) []agentcore.AgentMessage {
		if drainSteer != nil {
			if msgs := drainSteer(ctx); len(msgs) > 0 {
				return msgs
			}
		}
		if lastSeen > len(agentCtx.Messages) {
			lastSeen = len(agentCtx.Messages)
		}
		outputTokens, hadTool := goal.GoalTurnActivity(agentCtx.Messages[lastSeen:])
		lastSeen = len(agentCtx.Messages)
		s.goal.RecordIteration(outputTokens, hadTool)

		snap := s.goal.Snapshot()
		cont, terminal := goal.GoalFollowUpDecision(snap)
		if !cont {
			if terminal != agenttool.GoalIdle {
				s.goal.SetStatus(terminal)
			}
			return nil
		}
		return []agentcore.AgentMessage{agentcore.UserMessage{
			RoleField: agentcore.RoleUser,
			Content:   agentcore.ContentList{agentcore.NewTextContent(goal.FormatContinuation(snap))},
		}}
	}
	s.installPluginAsker(ctx, ch)
	return ch, startRunWithChan(ctx, ch, s.agentCtx, cfg, s.onEvent)
}

// interrupt cancels the in-flight run, if any. It is bound to Model.interruptFn
// by withSession so pressing Esc / Ctrl+C while running stops the current run
// instead of quitting the program (FR-14). Safe to call when no run is active.
func (s *runSession) interrupt() {
	if s.cancelRun != nil {
		s.cancelRun()
	}
}

// persist writes the messages produced since the last persist as a new branch
// descending from the active leaf, advancing the leaf and the persisted cursor.
// It mirrors cli.PersistTurn: growing the on-disk tree with AppendBranch (rather
// than a linear rewrite) keeps history intact. A no-op when nothing new was
// produced, so an idle turn-end never regenerates entry ids.
func (s *runSession) persist() error {
	// A compaction during the run rewrote Messages into a summary + recent tail,
	// so the append-a-tail branch model no longer holds: the prefix changed and
	// the slice may be shorter than persisted. Re-save the flattened context
	// linearly and reset the branch cursor to the new leaf, mirroring the REPL's
	// /compact handling.
	if s.compacted || s.persisted > len(s.agentCtx.Messages) {
		s.header.UpdatedAt = time.Now().UTC()
		cli.StampRuntimeConfig(&s.header, s.live)
		if err := s.store.Save(s.header, s.agentCtx.Messages); err != nil {
			return err
		}
		s.persisted = len(s.agentCtx.Messages)
		s.curLeaf = ""
		if _, entries, err := s.store.LoadEntries(s.header.ID); err == nil && len(entries) > 0 {
			s.curLeaf = entries[len(entries)-1].ID
		}
		s.compacted = false
		return nil
	}
	tail := s.agentCtx.Messages[s.persisted:]
	if len(tail) == 0 {
		return nil
	}
	s.header.UpdatedAt = time.Now().UTC()
	cli.StampRuntimeConfig(&s.header, s.live)
	leaf, err := s.store.AppendBranch(s.header, s.curLeaf, tail)
	if err != nil {
		return err
	}
	s.curLeaf = leaf
	s.persisted = len(s.agentCtx.Messages)
	return nil
}

// seedTranscript replays a resumed session's prior messages into the transcript
// so the user sees the conversation so far before re-prompting (the TUI analogue
// of repl.replayTranscript). User and assistant text become their respective
// blocks; each assistant tool call is rebuilt as a real tool card paired with
// its stored ToolResultMessage, so the command/input and output are visible and
// the card expands/collapses like a live one.
func seedTranscript(t *transcript, history []agentcore.Message) {
	results := make(map[string]agentcore.ToolResultMessage)
	for _, m := range history {
		if res, ok := m.(agentcore.ToolResultMessage); ok && res.ToolCallID != "" {
			results[res.ToolCallID] = res
		}
	}
	for _, m := range history {
		switch msg := m.(type) {
		case agentcore.UserMessage:
			if text := agentcore.ContentToText(msg.Content); text != "" {
				if runtime.IsSteeringPrompt(text) {
					t.addUserMidRun(text)
				} else {
					t.addUser(text)
				}
			}
		case agentcore.AssistantMessage:
			if text := agentcore.ContentToText(msg.Content); text != "" {
				t.finalizeTurn(msg)
			}
			for _, c := range msg.ToolCalls() {
				res, hasResult := results[c.ID]
				t.addToolCard(replayToolCard(c, res, hasResult))
			}
		}
	}
}

// replayToolCard rebuilds a tool card from a persisted tool call and its
// matching result. A call without a stored result (e.g. an interrupted run)
// still renders its input with a warning marker rather than an empty row.
func replayToolCard(call agentcore.ToolCallContent, res agentcore.ToolResultMessage, hasResult bool) *toolCard {
	card := &toolCard{
		id:    call.ID,
		name:  call.Name,
		input: argsToMap(call.Arguments),
		state: cardWarn,
	}
	if !hasResult {
		return card
	}
	if !res.IsError {
		card.state = cardSuccess
	}
	result := agentcore.ContentToText(res.Content)
	if diff, ok := ui.DiffFromDetails(res.Details); ok {
		card.diff = diff
		result = stripDiffTail(result)
	}
	card.response = parseToolResultFor(call.Name, result)
	return card
}
