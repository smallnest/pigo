// Package run holds the run-assembly layer (US-005, #362): the shared setup that
// both the interactive REPL and the headless driver need — resolving the
// provider, building the tool set rooted at the working directory, discovering
// skills and plugins, and constructing the loop RunConfig. Pulling it out of
// cmd/pigo lets the subpackages assemble a run through one exported API instead
// of duplicating the wiring.
package run

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/agenttool"
	"github.com/smallnest/pigo/internal/builtinskills"
	"github.com/smallnest/pigo/internal/cli/config"
	"github.com/smallnest/pigo/internal/hooks"
	"github.com/smallnest/pigo/internal/memory"
	"github.com/smallnest/pigo/internal/plugin"
	"github.com/smallnest/pigo/internal/provider"
	"github.com/smallnest/pigo/internal/review"
	"github.com/smallnest/pigo/internal/runtime"
	"github.com/smallnest/pigo/internal/semantic"
	"github.com/smallnest/pigo/internal/swarm"
	"github.com/smallnest/pigo/internal/trust"
	"github.com/smallnest/pigo/internal/verification"
	"github.com/smallnest/pigo/internal/workspace"
)

// Env is the environment every run shares: the working directory, the tool set
// rooted at it, the resolved provider, and the system prompt. It is assembled
// once (SetupEnv) and consumed by whichever driver runs.
type Env struct {
	Cwd          string
	Tools        []agentcore.AgentTool
	Provider     provider.Provider
	ProviderName string
	SysPrompt    string

	// Skills is the discovered skill set (loaded once here, empty under
	// --no-skills). It is threaded into the REPL so each skill is registered as a
	// /skill-name command, and the model-invocable subset is already injected into
	// SysPrompt.
	Skills []*runtime.Skill

	// Plugins holds any loaded external plugins so the caller can Close them when
	// the run ends. It is nil when no plugins were discovered.
	Plugins *plugin.Manager

	// Memory is the persistent memory store opened once for the run (issue #481),
	// or nil when persistent memory is disabled (memory.enabled=false), tools are
	// disabled (--no-tools), or the store could not be opened (a non-fatal
	// failure). When non-nil the caller MUST Close it when the run ends. The store
	// is also handed to the memory_search tool (in Tools) and, through it, the
	// per-turn memory reminder provider, so this field exists mainly so the owner
	// can close the DB — downstream wiring reaches the store via the tool.
	Memory *memory.Store

	// Schedule is the session-local reminder scheduler (issue #565), or nil when
	// tools are disabled. Its schedule_* tools are already in Tools; the store is
	// surfaced so run assembly can wire due-reminder delivery into the loop's
	// GetFollowUpMessages seam (see NewConfig) and front-ends can reach it via
	// agenttool.ScheduleFromTools.
	Schedule *agenttool.Schedule

	// Swarm is the multi-agent swarm coordinator manager (with per-worker LLM
	// resolution and git worktree isolation), or nil when tools are disabled.
	// Callers MUST Close it on shutdown to stop any background workers.
	Swarm *swarm.Manager

	// Resolver is the shared LLMResolver backing both `task` and `swarm`. Kept
	// separate from Swarm so drivers can still bind live parent settings onto
	// `task` even when tool policy removes `swarm`.
	Resolver *swarm.LLMResolver

	// Optional v2 subsystem handles (all nil when disabled for zero overhead).
	Features     config.ResolvedFeatures
	Mutation     *agenttool.MutationService
	Evidence     *verification.EvidenceStore
	DeliveryGate *review.DeliveryGate
	Semantic     *semantic.Manager
	Workspace    *workspace.Manager
}

// CloseFeatures releases optional v2 subsystem resources (stopping any lazily
// started LSP process and destroying any active candidate worktrees).
func (e Env) CloseFeatures() {
	if e.Semantic != nil {
		_ = e.Semantic.Close()
	}
	if e.Workspace != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		e.Workspace.DestroyAll(ctx)
	}
}

// SetupEnvWithFeatures is like SetupEnv with explicit resolved v2 feature flags.
func SetupEnvWithFeatures(model, baseURL, protocol, providerName, apiKey string, noTools, noSkills bool, systemPrompt string, appendSystemPrompt []string, memEnabled bool, policy ToolPolicy, workingDir string, features config.ResolvedFeatures) (Env, error) {
	return setupEnv(model, baseURL, protocol, providerName, apiKey, noTools, noSkills, systemPrompt, appendSystemPrompt, memEnabled, policy, workingDir, true, features)
}

// SetupEnv resolves the provider for model/baseURL, builds the tool set rooted
// at the working directory, and constructs the system prompt — the setup the
// REPL and headless drivers both need. systemPrompt, when non-empty, replaces
// the default base instruction (mirrors pi's --system-prompt); appendSystemPrompt
// entries are each resolved (a path to an existing file is read, otherwise the
// value is literal text) and layered onto the end of the prompt (mirrors pi's
// --append-system-prompt). apiKey is the resolved credential (CLI --api-key or
// config.toml) used as the override for sub-agent credential resolution so
// dispatched task children authenticate the same way the parent does. policy is
// the --allowed-tools/--disallowed-tools boundary; it is validated against the
// fully assembled tool set and then applied, so an unknown tool name is a usage
// error rather than exiting so the caller owns exit-code mapping. workingDir,
// when non-empty, overrides the process working directory as the root of the
// tool set and the anchor of the system prompt (the SDK's per-session working
// directory); an empty value keeps the process working directory.
func SetupEnv(model, baseURL, protocol, providerName, apiKey string, noTools, noSkills bool, systemPrompt string, appendSystemPrompt []string, memEnabled bool, policy ToolPolicy, workingDir string) (Env, error) {
	return setupEnv(model, baseURL, protocol, providerName, apiKey, noTools, noSkills, systemPrompt, appendSystemPrompt, memEnabled, policy, workingDir, true, config.DefaultResolvedFeatures())
}

// SetupEnvHermetic is like SetupEnv but skips automatic external plugin
// discovery from ~/.pigo/plugins so embedded SDK sessions stay hermetic and do
// not execute arbitrary host binaries by default.
func SetupEnvHermetic(model, baseURL, protocol, providerName, apiKey string, noTools, noSkills bool, systemPrompt string, appendSystemPrompt []string, memEnabled bool, policy ToolPolicy, workingDir string) (Env, error) {
	return setupEnv(model, baseURL, protocol, providerName, apiKey, noTools, noSkills, systemPrompt, appendSystemPrompt, memEnabled, policy, workingDir, false, config.DefaultResolvedFeatures())
}

func setupEnv(model, baseURL, protocol, providerName, apiKey string, noTools, noSkills bool, systemPrompt string, appendSystemPrompt []string, memEnabled bool, policy ToolPolicy, workingDir string, discoverPlugins bool, features config.ResolvedFeatures) (Env, error) {
	if features.WorkspaceMode == "" && features.ReviewLevel == "" {
		features = config.DefaultResolvedFeatures()
	}
	if err := features.Validate(); err != nil {
		return Env{}, err
	}
	cwd := workingDir
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	prov, resolvedName, err := provider.ResolveProvider(model, baseURL, protocol, providerName, os.Getenv)
	if err != nil {
		return Env{}, err
	}
	appends, err := resolveAppendInstructions(appendSystemPrompt)
	if err != nil {
		return Env{}, err
	}
	tools := BuiltinTools(cwd, noTools)

	// Wire optional v2 subsystems strictly when enabled (zero overhead when off).
	var (
		mutator *agenttool.MutationService
		evStore *verification.EvidenceStore
		gate    *review.DeliveryGate
		semMgr  *semantic.Manager
		wsMgr   *workspace.Manager
	)
	if !noTools && (features.ReviewEnabled || features.SemanticEnabled || features.WorkspaceMode == config.WorkspaceModeWorktree) {
		snap := SnapshotRecorderFromTools(tools)
		mutator = agenttool.NewMutationService(cwd, ReadableExtraRoots(), snap)
		for _, t := range tools {
			switch ft := t.(type) {
			case *agenttool.WriteTool:
				ft.Mutator = mutator
			case *agenttool.EditTool:
				ft.Mutator = mutator
			}
		}
	}
	if !noTools && features.ReviewEnabled {
		evStore = verification.NewEvidenceStore()
		gate = review.NewDeliveryGate(review.GateConfig{
			Cwd:      cwd,
			Level:    features.ReviewLevel,
			Adaptive: features.ReviewAdaptive,
			Learn:    features.ReviewLearn,
			Reviewer: IndependentReviewer(features.ReviewAgentConnection),
			Evidence: evStore,
		})
		if mutator != nil {
			mutator.OnMutate(func(ev agenttool.MutationEvent) {
				evStore.InvalidateAll()
				gate.RecordMutation(ev)
			})
		}
	}
	if !noTools && features.SemanticEnabled {
		semMgr = semantic.NewManager(cwd, mutator)
		if mutator != nil {
			mutator.OnMutate(semMgr.OnFileMutated)
		}
		tools = append(tools, semMgr.Tools()...)
	}
	if !noTools && (evStore != nil || gate != nil || semMgr != nil) {
		for _, t := range tools {
			if bt, ok := t.(*agenttool.BashTool); ok {
				bt.OnFilesMutated = func(paths []string) {
					if evStore != nil {
						evStore.InvalidateAll()
					}
					for _, p := range paths {
						ev := agenttool.MutationEvent{Path: p, Action: "modify"}
						if gate != nil {
							gate.RecordMutation(ev)
						}
						if semMgr != nil {
							semMgr.OnFileMutated(ev)
						}
					}
				}
			}
		}
	}
	if !noTools && features.WorkspaceMode == config.WorkspaceModeWorktree {
		if base, berr := workspace.CaptureBaseline(context.Background(), cwd, workspace.BaselineOptions{}); berr == nil {
			wsMgr = workspace.NewManager(base, "")
		}
	}
	// Open the persistent memory store once (issue #481) and expose it as the
	// memory_search tool so the agent can recall earlier context. Memory is a
	// tool, so it is skipped under --no-tools; memory.enabled=false disables it
	// too. Opening is non-fatal: a failure logs and leaves memory off, matching
	// the "fall back to file-based auto-memory" contract.
	var memStore *memory.Store
	if !noTools {
		if store, err := OpenMemoryStore(memEnabled); err != nil {
			fmt.Fprintf(os.Stderr, "pigo: memory disabled: %v\n", err)
		} else if store != nil {
			memStore = store
			tools = append(tools, &agenttool.MemorySearchTool{Store: store})
		}
	}
	// Wire the generic task tool (US-002, #454) and the swarm coordinator tool
	// unless tools are disabled. Both share one LLMResolver (so either tool can
	// run a child on a different model/provider/connection than the parent) and
	// one semaphore capping total concurrent child runs.
	var swarmMgr *swarm.Manager
	var llmResolver *swarm.LLMResolver
	if !noTools {
		var fileCfg config.FileConfig
		if discoverPlugins {
			if cfg, cfgErr := config.LoadFileConfig(config.FileConfigPath()); cfgErr == nil {
				fileCfg = cfg
			}
		}
		maxWorkers := resolveMaxWorkers(os.Getenv, fileCfg.Swarm.MaxWorkers)
		sem := make(chan struct{}, maxWorkers)
		// The child resolves credentials the same way the parent does: env/OAuth via
		// a fresh store, plus the CLI/config api key as an override. Without the
		// override a child would get an empty key whenever auth comes from config.toml
		// or --api-key (not an env var), leaving every sub-agent unauthenticated.
		childCreds := provider.NewCredentialStore(nil)
		childCreds.SetOverride(resolvedName, apiKey)
		resolver := swarm.NewLLMResolver(func() swarm.ParentLLM {
			return swarm.ParentLLM{
				Model:        model,
				ProviderName: resolvedName,
				Provider:     prov,
				BaseURL:      baseURL,
				Protocol:     protocol,
				GetAPIKey:    childCreds.GetAPIKey,
			}
		}, fileCfg, os.Getenv)
		llmResolver = resolver
		taskResolver := func(req runtime.SubAgentModelRequest) (runtime.RunConfig, error) {
			resolved, err := resolver.Resolve(swarm.ModelRequest{
				Model:         req.Model,
				Provider:      req.Provider,
				Connection:    req.Connection,
				ThinkingLevel: req.ThinkingLevel,
			})
			if err != nil {
				return runtime.RunConfig{}, err
			}
			return swarm.BuildRunConfig(resolved, ChildToolSet(cwd, policy)), nil
		}
		tools = append(tools, runtime.NewTaskToolWithResolver(taskResolver, sem))

		swarmMgr = swarm.NewManager(swarm.ManagerConfig{
			RepoRoot: cwd,
			Resolver: resolver,
			ChildTools: func(workDir string) []agentcore.AgentTool {
				return ChildToolSet(workDir, policy)
			},
			Sem:          sem,
			DefaultModel: fileCfg.Swarm.DefaultModel,
		})
		tools = append(tools, swarmMgr.Tool())
	}
	// Wire the session-local reminder scheduler (issue #565) unless tools are
	// disabled: three schedule_* tools over one in-memory store, whose due
	// reminders are delivered as follow-up user turns through the loop's
	// GetFollowUpMessages seam. The store is surfaced on Env so run assembly
	// (NewConfig) and front-ends (ScheduleFromTools) can wire delivery.
	var sched *agenttool.Schedule
	if !noTools {
		sched = agenttool.NewSchedule()
		tools = append(tools, agenttool.ScheduleTools(sched)...)
	}
	// Discover external plugins (US-016) and append their tools. Plugin loading
	// is fault-tolerant: a plugin that fails to start is logged and skipped, and
	// disabling tools (--no-tools) skips plugin discovery entirely.
	var mgr *plugin.Manager
	if !noTools && discoverPlugins {
		if m, err := plugin.Discover(PluginsDir(), os.Stderr, os.Stderr); err == nil {
			tools = append(tools, m.Tools()...)
			mgr = m
		} else {
			fmt.Fprintf(os.Stderr, "pigo: plugin discovery failed: %v\n", err)
		}
	}
	// Enforce the --allowed-tools/--disallowed-tools boundary now that the set is
	// complete. Validation must happen here rather than at flag-parse time: plugin
	// and memory tool names only exist at runtime, so an earlier check would reject
	// legitimate names. Filtering here — at the registration layer, before the
	// BeforeToolCall confirmation gate — is what makes the boundary structural: a
	// removed tool is never advertised and never dispatchable, so --approve cannot
	// widen it.
	if err := ValidateToolPolicy(tools, policy); err != nil {
		return Env{}, err
	}
	tools = ApplyToolPolicy(tools, policy)
	if swarmMgr != nil && (policy.Denies("swarm") || (!hasTool(tools, "swarm") && !policy.FromProfile)) {
		swarmMgr.Close()
		swarmMgr = nil
	}
	if len(tools) == 0 && !noTools && !policy.IsZero() {
		fmt.Fprintln(os.Stderr, "pigo: warning: the tool policy removed every tool; the model will run without tools")
	}
	// --no-tools already disables everything, so a tool policy alongside it has
	// no effect — and because the set is empty, ValidateToolPolicy above skipped
	// name validation, meaning a typo here would otherwise pass unnoticed. Say so
	// rather than letting the user believe a boundary is in force.
	if noTools && !policy.IsZero() {
		fmt.Fprintln(os.Stderr, "pigo: warning: --no-tools disables all tools; --allowed-tools/--disallowed-tools are ignored (and unvalidated)")
	}
	// Load skills once (shared between prompt injection and /skill-name
	// registration). A partial parse error still yields the skills that DID load,
	// so one malformed file is a non-fatal warning rather than a hard failure.
	skills, err := LoadSkills(noSkills)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pigo: skills: %v\n", err)
	}
	// The model can load a skill's body via read or bash (preferring read when
	// both exist). EnabledTools prunes task/swarm guidance when absent.
	sysPrompt, err := runtime.BuildSystemPrompt(runtime.PromptConfig{
		BaseInstruction:    systemPrompt,
		WorkingDir:         cwd,
		Root:               cwd,
		AppendInstructions: appends,
		Skills:             skills,
		ReadToolAvailable:  hasTool(tools, "read"),
		BashToolAvailable:  hasTool(tools, "bash"),
		EnabledTools:       toolNamesNonNil(tools),
	})
	if err != nil {
		return Env{}, err
	}
	return Env{
		Cwd:          cwd,
		Tools:        tools,
		Provider:     prov,
		ProviderName: resolvedName,
		SysPrompt:    sysPrompt,
		Skills:       skills,
		Plugins:      mgr,
		Memory:       memStore,
		Schedule:     sched,
		Swarm:        swarmMgr,
		Resolver:     llmResolver,
		Features:     features,
		Mutation:     mutator,
		Evidence:     evStore,
		DeliveryGate: gate,
		Semantic:     semMgr,
		Workspace:    wsMgr,
	}, nil
}

// hasTool reports whether a tool matching name is present in the tool set.
func hasTool(tools []agentcore.AgentTool, name string) bool {
	for _, t := range tools {
		if strings.EqualFold(t.Name(), name) {
			return true
		}
	}
	return false
}

// toolNamesNonNil returns a non-nil slice of tool names so BuildSystemPrompt
// distinguishes "no tools enabled" from "unspecified (keep full default prompt)".
func toolNamesNonNil(tools []agentcore.AgentTool) []string {
	out := make([]string, len(tools))
	for i, t := range tools {
		out[i] = t.Name()
	}
	return out
}

// resolveAppendInstructions maps each --append-system-prompt value to the text
// to append. Following pi, a value that names an existing regular file is read
// and its contents are appended; any other value (a non-existent path, or a
// directory) is treated as literal text. Only a value that stats as a regular
// file but then fails to read (e.g. a permission error) is reported, so a
// genuinely broken file path is not silently appended verbatim.
func resolveAppendInstructions(values []string) ([]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(values))
	for _, v := range values {
		info, statErr := os.Stat(v)
		if statErr == nil && !info.IsDir() {
			data, err := os.ReadFile(v)
			if err != nil {
				return nil, fmt.Errorf("read --append-system-prompt file %q: %w", v, err)
			}
			out = append(out, string(data))
			continue
		}
		out = append(out, v)
	}
	return out, nil
}

// BuiltinTools returns the default file/shell tool set rooted at cwd, or nil
// when tools are disabled.
func BuiltinTools(cwd string, disabled bool) []agentcore.AgentTool {
	if disabled {
		return nil
	}
	// A single recorder is shared by the write, edit, and bash tools so /rewind
	// can roll back mutations from a turn regardless of which tool made them.
	snap := agenttool.NewFileSnapshotRecorder()
	snap.EnableGit(cwd)
	// A single job store is shared by bash, bash_output and kill_bash so a
	// background command launched by bash is visible to the drain/kill tools.
	jobs := agenttool.NewBashJobStore()
	return []agentcore.AgentTool{
		&agenttool.ReadTool{Root: cwd, ExtraRoots: ReadableExtraRoots()},
		&agenttool.WriteTool{Root: cwd, ExtraRoots: ReadableExtraRoots(), Snap: snap},
		&agenttool.EditTool{Root: cwd, ExtraRoots: ReadableExtraRoots(), Snap: snap},
		&agenttool.GrepTool{Root: cwd},
		&agenttool.FindTool{Root: cwd},
		&agenttool.BashTool{Dir: cwd, Jobs: jobs, Snap: snap},
		&agenttool.BashOutputTool{Jobs: jobs},
		&agenttool.BashKillTool{Jobs: jobs},
		&agenttool.WebFetchTool{},
		&agenttool.WebSearchTool{},
		// web_search rides the same registry and tool policy as the local tools
		// but is executed by the provider: on the OpenAI Responses wire it lets
		// the model search and answer in a single round instead of paying a whole
		// extra turn for a pigo-dispatched search. Other wires skip it.
		&agenttool.NativeWebSearchTool{},
	}
}

// BuiltinToolsExcept returns the default builtin tool set (BuiltinTools) with
// any tool whose name matches one of the except names removed. It backs the
// nesting guard for the generic task tool: a child sub-agent's registry is built
// with "task" excluded so a child can never spawn further sub-agents, capping
// delegation depth at one. With no except names it is equivalent to BuiltinTools.
func BuiltinToolsExcept(cwd string, disabled bool, except ...string) []agentcore.AgentTool {
	all := BuiltinTools(cwd, disabled)
	if len(except) == 0 || len(all) == 0 {
		return all
	}
	skip := make(map[string]struct{}, len(except))
	for _, n := range except {
		skip[n] = struct{}{}
	}
	out := make([]agentcore.AgentTool, 0, len(all))
	for _, t := range all {
		if _, ok := skip[t.Name()]; ok {
			continue
		}
		out = append(out, t)
	}
	return out
}

// ReadableExtraRoots returns trusted directories the file tools may reach beyond
// the workspace root. The skills directory is included so the model can load the
// absolute SKILL.md paths pigo advertises in the system prompt, and author or
// update skills there (they otherwise resolve outside the workspace and are
// rejected). An empty skills dir is dropped, so this stays a no-op when the home
// directory cannot be resolved.
func ReadableExtraRoots() []string {
	if dir := SkillsDir(); dir != "" {
		return []string{dir}
	}
	return nil
}

// PlanModeTools returns the TransformTools filter and an optional temporary
// read-only ToolRegistry for Plan Mode. When tools are enabled (e.g. bash-only)
// but FilterPlanTools strips every tool, temporary read/grep/find tools are
// supplied for the duration of Plan Mode so the model can still inspect code
// read-only. When --no-tools left base empty, or read-only tools already exist,
// it returns runtime.FilterPlanTools and a nil registry.
func PlanModeTools(cwd string, base []agentcore.AgentTool) (func([]agentcore.AgentTool) []agentcore.AgentTool, *agenttool.ToolRegistry) {
	filtered := runtime.FilterPlanTools(base)
	if len(filtered) == 0 && len(base) > 0 {
		ro := []agentcore.AgentTool{
			&agenttool.ReadTool{Root: cwd, ExtraRoots: ReadableExtraRoots()},
			&agenttool.GrepTool{Root: cwd},
			&agenttool.FindTool{Root: cwd},
		}
		return func([]agentcore.AgentTool) []agentcore.AgentTool { return ro }, ToolRegistry(ro)
	}
	return runtime.FilterPlanTools, nil
}

// ToolRegistry builds a registry from the given tools (skipping any that fail to
// register, e.g. a bad schema, which should not happen for built-ins).
func ToolRegistry(tools []agentcore.AgentTool) *agenttool.ToolRegistry {
	reg := agenttool.NewToolRegistry()
	for _, t := range tools {
		_ = reg.Register(t)
	}
	return reg
}

// TodoReminders builds the per-turn system-reminder registry for a tool set.
// It delegates to RemindersForEnv(tools, nil).
func TodoReminders(tools []agentcore.AgentTool) *runtime.ReminderRegistry {
	return RemindersForEnv(tools, nil)
}

// RemindersForEnv builds the per-turn system-reminder registry. The date
// provider is always included; memory auto-recall binds to mem when non-nil,
// falling back to a MemorySearchTool's store inside tools when mem is nil.
// This keeps memory recall active even when memory_search is hidden by a tool
// profile such as bash-only.
func RemindersForEnv(tools []agentcore.AgentTool, mem *memory.Store) *runtime.ReminderRegistry {
	providers := []runtime.ReminderProvider{&runtime.DateReminderProvider{}}
	if mem != nil {
		providers = append(providers, &runtime.MemoryReminderProvider{Store: mem})
	} else {
		for _, t := range tools {
			if mt, ok := t.(*agenttool.MemorySearchTool); ok && mt.Store != nil {
				providers = append(providers, &runtime.MemoryReminderProvider{Store: mt.Store})
				break
			}
		}
	}
	return runtime.NewReminderRegistry(providers...)
}

// MemoryRoot returns mem.Root() when mem is non-nil, otherwise falling back to
// MemoryRootFromTools(tools).
func MemoryRoot(tools []agentcore.AgentTool, mem *memory.Store) string {
	if mem != nil {
		return mem.Root()
	}
	return MemoryRootFromTools(tools)
}

// MemoryRootFromTools returns the persistent memory root the run's memory_search
// tool is backed by (its Store.Root()), or "" when persistent memory is not wired
// into this tool set (memory.enabled=false, --no-tools, or the store failed to
// open). It is the canonical source of the memory root for checkpoint persistence
// and context rebuild (<root>/sessions/<id>/checkpoint.md): callers resolve the
// root through the opened store rather than re-deriving it from the session store.
func MemoryRootFromTools(tools []agentcore.AgentTool) string {
	for _, t := range tools {
		if mt, ok := t.(*agenttool.MemorySearchTool); ok && mt.Store != nil {
			return mt.Store.Root()
		}
	}
	return ""
}

// MemoryStoreFromTools returns the persistent memory Store backing the run's
// memory_search tool, or nil when persistent memory is not wired into this tool
// set. It lets status commands (/memory) inspect the live store without
// re-opening the database.
func MemoryStoreFromTools(tools []agentcore.AgentTool) *memory.Store {
	for _, t := range tools {
		if mt, ok := t.(*agenttool.MemorySearchTool); ok && mt.Store != nil {
			return mt.Store
		}
	}
	return nil
}

// SnapshotRecorderFromTools returns the shared FileSnapshotRecorder backing the
// run's write/edit/bash tools, or nil when tools are disabled (--no-tools).
func SnapshotRecorderFromTools(tools []agentcore.AgentTool) *agenttool.FileSnapshotRecorder {
	for _, t := range tools {
		switch tool := t.(type) {
		case *agenttool.WriteTool:
			if tool.Snap != nil {
				return tool.Snap
			}
		case *agenttool.EditTool:
			if tool.Snap != nil {
				return tool.Snap
			}
		case *agenttool.BashTool:
			if tool.Snap != nil {
				return tool.Snap
			}
		}
	}
	return nil
}

// resolveMaxWorkers applies precedence: PIGO_MAX_SUBAGENTS env > config
// [swarm].max_workers > runtime.DefaultMaxSubagents (4), floored at 1.
func resolveMaxWorkers(getenv func(string) string, cfgMax int) int {
	if getenv != nil {
		if v := strings.TrimSpace(getenv("PIGO_MAX_SUBAGENTS")); v != "" {
			if n, err := strconv.Atoi(v); err == nil {
				if n < 1 {
					return 1
				}
				return n
			}
		}
	}
	if cfgMax > 0 {
		return cfgMax
	}
	return runtime.DefaultMaxSubagents
}

// SwarmFromTools returns the swarm.Manager backing the run's swarm tool, or
// nil when swarm is not wired into this tool set (e.g. --no-tools or filtered
// out by tool policy).
func SwarmFromTools(tools []agentcore.AgentTool) *swarm.Manager {
	for _, t := range tools {
		if st, ok := t.(*swarm.SwarmTool); ok {
			return st.Manager()
		}
	}
	return nil
}

// EnsureSwarmTool appends mgr.Tool() to tools on demand when mgr is non-nil and
// SwarmFromTools(tools) is nil, returning the updated slice and whether it was
// added. Used when /swarm launches under a tool_profile that hides swarm from
// ordinary turns.
func EnsureSwarmTool(tools []agentcore.AgentTool, mgr *swarm.Manager) ([]agentcore.AgentTool, bool) {
	if mgr == nil || SwarmFromTools(tools) != nil {
		return tools, false
	}
	return append(tools, mgr.Tool()), true
}

// BashJobStoreFromTools returns the shared BashJobStore backing the run's bash /
// bash_output / kill_bash tools, or nil when the shell tool is disabled. The
// REPL uses it to kill any still-running background jobs on exit so they are not
// orphaned.
func BashJobStoreFromTools(tools []agentcore.AgentTool) *agenttool.BashJobStore {
	for _, t := range tools {
		if bt, ok := t.(*agenttool.BashTool); ok && bt.Jobs != nil {
			return bt.Jobs
		}
	}
	return nil
}

// MemoryDir returns the persistent memory root directory: $PIGO_HOME/memory, or
// ~/.pigo/memory by default (a single global store so cross-project "global"
// memories are searchable, mirroring the session store's ~/.pigo base). It
// returns "" when the home directory cannot be resolved and no override is set.
func MemoryDir() string {
	dir := os.Getenv("PIGO_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(home, ".pigo")
	}
	return filepath.Join(dir, "memory")
}

// OpenMemoryStore opens the persistent memory store under MemoryDir() (index DB
// at <root>/index.db). It returns (nil, nil) — not an error — when persistent
// memory is disabled (memEnabled=false) or the home dir is unresolvable, so the
// caller degrades to file-based auto-memory without treating the off state as a
// failure. A genuine open failure is returned as an error for the caller to log
// non-fatally.
func OpenMemoryStore(memEnabled bool) (*memory.Store, error) {
	if !memEnabled {
		return nil, nil
	}
	root := MemoryDir()
	if root == "" {
		return nil, nil
	}
	dbPath := filepath.Join(root, "index.db")
	return memory.Open(dbPath, root, "")
}

// SkillsDir returns the directory skills are loaded from. It defaults to
// ~/.agents/skills, overridable via PIGO_SKILLS_DIR. An empty string is returned
// when the home directory cannot be resolved and no override is set.
func SkillsDir() string {
	if dir := os.Getenv("PIGO_SKILLS_DIR"); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".agents", "skills")
}

// LoadSkills discovers skills from SkillsDir() once, for both prompt injection
// and /skill-name registration. Under --no-skills it is a no-op. Built-in skills
// are bootstrapped into the skills dir first, then the directory is loaded.
func LoadSkills(noSkills bool) ([]*runtime.Skill, error) {
	if noSkills {
		return nil, nil
	}
	var blog io.Writer
	if os.Getenv("PIGO_DEBUG") != "" {
		blog = os.Stderr
	}
	builtinskills.Bootstrap(ConfigDir(), SkillsDir(), blog)
	dir := SkillsDir()
	if dir == "" {
		return nil, nil
	}
	return runtime.LoadSkillsDir(dir)
}

// PluginsDir returns the directory external plugins are discovered from:
// $PIGO_HOME/plugins, or ~/.pigo/plugins by default. An empty string is returned
// when the home directory cannot be resolved and no override is set (Discover
// then treats it as "no plugins").
func PluginsDir() string {
	dir := os.Getenv("PIGO_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(home, ".pigo")
	}
	return filepath.Join(dir, "plugins")
}

// ConfigDir returns the directory pigo reads its global config layer from:
// $PIGO_HOME, or ~/.pigo by default. An empty string is returned when the home
// directory cannot be resolved and no override is set (the caller then treats
// the global layer as absent).
func ConfigDir() string {
	dir := os.Getenv("PIGO_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(home, ".pigo")
	}
	return dir
}

// ResolveThinkingLevel resolves the effective reasoning-effort level through the
// layered config chain (US-023): default < global < project < env < CLI flag.
// The global layer is $PIGO_HOME/config.json (or ~/.pigo/config.json); the
// project layer is ./.pigo/config.json in the working directory. A malformed
// layer file or an invalid resolved value is a hard error, surfaced to the
// caller for exit-code mapping. cliLevel is the raw --thinking-level flag ("" =
// unset, so lower layers show through).
func ResolveThinkingLevel(cliLevel string) (agentcore.ThinkingLevel, error) {
	def := runtime.DefaultConfigLayer()
	layers := []*runtime.ConfigLayer{&def}

	if dir := ConfigDir(); dir != "" {
		global, err := runtime.LoadConfigLayer(filepath.Join(dir, "config.json"))
		if err != nil {
			return "", err
		}
		layers = append(layers, global)
	}
	project, err := runtime.LoadConfigLayer(filepath.Join(".pigo", "config.json"))
	if err != nil {
		return "", err
	}
	layers = append(layers, project)

	env := runtime.EnvConfigLayer(os.Getenv)
	layers = append(layers, &env)

	if v := strings.TrimSpace(cliLevel); v != "" {
		cli := runtime.ConfigLayer{ThinkingLevel: &v}
		layers = append(layers, &cli)
	}

	cfg, err := runtime.ResolveConfig(layers...)
	if err != nil {
		return "", err
	}
	return cfg.ThinkingLevel, nil
}

// ResolveHookSet resolves the effective hook set through the same layered config
// chain as ResolveThinkingLevel (default < global < project < env), with one
// difference required by FR-14: the project layer (./.pigo/config.json under
// cwd) is only merged when the directory is trusted. An untrusted directory
// therefore contributes no hooks, so a checked-out repo cannot run arbitrary
// commands until the user trusts it. A malformed layer file is a hard error,
// surfaced to the caller. The returned set is empty (len 0) when no layer
// defines hooks, which InstallHooks treats as "no hooks" (FR-18).
func ResolveHookSet(cwd string, trusted bool) (hooks.HookSet, error) {
	layers, err := ResolveHookLayers(cwd, trusted)
	if err != nil {
		return nil, err
	}
	return MergeHookLayers(layers), nil
}

// Trusted reports whether cwd is a trusted directory per the shared trust store
// ($PIGO_HOME/trust.json). It is the trust gate for the non-interactive drivers
// (headless / TUI / sub-agent) that have no live trust.Manager to consult, so
// ResolveHookSet can honor FR-14 uniformly. A missing or unreadable store is
// treated as untrusted (fail closed): a directory only runs project-layer hooks
// after the user has explicitly trusted it.
func Trusted(cwd string) bool {
	m, err := trust.NewManager(trust.DefaultPath())
	if err != nil || m == nil {
		return false
	}
	return m.IsTrusted(cwd)
}

// NewConfig builds the loop configuration shared by every driver: the provider
// stream, the dynamic API-key resolver, and the tool registry. It is the single
// definition of "how a run is wired", so the REPL (streamRun) and the headless
// driver cannot drift apart.
func NewConfig(model, providerName string, thinking agentcore.ThinkingLevel, prov provider.Provider, creds *provider.CredentialStore, reg *agenttool.ToolRegistry, reminders *runtime.ReminderRegistry, sched *agenttool.Schedule) runtime.RunConfig {
	cfg := runtime.RunConfig{
		LoopConfig: runtime.LoopConfig{
			Model:         model,
			Provider:      providerName,
			ThinkingLevel: thinking,
			Stream:        provider.StreamFnFromProvider(prov),
			GetAPIKey:     creds.GetAPIKey,
		},
		Batch: agenttool.BatchConfig{
			ToolExecutorConfig: agenttool.ToolExecutorConfig{Registry: reg},
		},
		Reminders: reminders,
	}
	// Due session-local reminders ride the follow-up seam (issue #565): when the
	// run is about to settle, the loop consults the scheduler and queues each due
	// reminder as a normal user turn. A nil scheduler leaves the seam unwired.
	if sched != nil {
		cfg.GetFollowUpMessages = sched.FollowUpMessages
	}
	return cfg
}
