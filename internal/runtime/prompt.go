// This file implements system-prompt assembly (US-021, #40), the pigo port of
// pi's prompt construction. A run's system prompt is built from three layers,
// in order:
//
//  1. a base instruction (who the agent is and how it should behave),
//  2. an environment block (working directory, OS/arch), and
//  3. every AGENTS.md found on the path from a root directory down to the
//     working directory, concatenated general-to-specific.
//
// The AGENTS.md ordering mirrors zero/pi's monorepo behavior: a repo-root
// AGENTS.md states broad conventions, and a nested package's AGENTS.md refines
// them, so the more specific file appears later and takes precedence in the
// model's reading.
package runtime

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// agentsFileName is the per-directory instruction file injected into the system
// prompt, general-to-specific from the root down to the working directory.
const agentsFileName = "AGENTS.md"

// PromptConfig configures system-prompt assembly. The zero value is usable: it
// produces the base instruction plus an environment block for the process
// working directory, with no AGENTS.md injection.
type PromptConfig struct {
	// BaseInstruction is the leading text of the system prompt. When empty,
	// DefaultBaseInstruction is used.
	BaseInstruction string
	// WorkingDir is the directory the run operates in. When empty, the process
	// working directory (os.Getwd) is used. It anchors both the environment
	// block and the lower bound of the AGENTS.md walk.
	WorkingDir string
	// Root bounds the AGENTS.md walk at its top. AGENTS.md files are injected for
	// every directory from Root down to WorkingDir, inclusive. When empty, only
	// WorkingDir's own AGENTS.md (if any) is considered — no ancestor walk.
	Root string
	// AppendInstructions are appended verbatim to the end of the assembled
	// prompt, in order, each preceded by a blank line. This is the sink for
	// --append-system-prompt (mirrors pi): extra guidance layered after the base
	// instruction, environment block, and AGENTS.md. Empty entries are skipped.
	AppendInstructions []string
	// Now is retained for source compatibility. The date no longer enters the
	// system prompt: it changes daily (and across midnight mid-session) and
	// would break the prompt-cache prefix. DateReminderProvider delivers it
	// as ephemeral per-turn context instead.
	Now func() time.Time
	// ReadFile reads a file's contents. When nil, os.ReadFile is used. Injected
	// for tests so AGENTS.md layout can be faked without touching disk.
	ReadFile func(path string) ([]byte, error)
	// Skills are the model-invocable skills to advertise in an <available_skills>
	// index at the end of the prompt (mirrors pi's progressive disclosure). The
	// index carries one line per skill — name, a bounded description summary,
	// and the absolute SKILL.md path — so the block stays cheap however many
	// skills exist; the model reads a matching skill's file on demand for the
	// full description and body. Skills flagged disable-model-invocation are
	// filtered out by FormatSkillsForPrompt. Empty means no skills block.
	Skills []*Skill
	// ReadToolAvailable signals whether the read tool is in the current tool set.
	// Skills are advertised when either ReadToolAvailable or BashToolAvailable is
	// true (preferring read when both are available).
	ReadToolAvailable bool
	// BashToolAvailable signals whether the bash tool is in the current tool set.
	// When ReadToolAvailable is false and BashToolAvailable is true, skills are
	// still advertised with bash loading instructions.
	BashToolAvailable bool
	// EnabledTools, when non-nil (including an empty slice), lets
	// BuildSystemPrompt prune task/swarm guidance from the default base
	// instruction to match the active tool set. nil preserves DefaultBaseInstruction.
	EnabledTools []string
}

const coreBaseInstruction = "You are pigo, a helpful coding agent. " +
	"Use the available tools to inspect files and accomplish the user's request precisely and concisely."

// DefaultBaseInstruction is the leading system-prompt text used when
// PromptConfig.BaseInstruction is empty.
const DefaultBaseInstruction = coreBaseInstruction + "\n\n" +
	parallelToolsGuide + "\n\n" +
	taskGuide + "\n\n" +
	swarmGuide

// parallelToolsGuide tells the model to batch tool calls that do not depend on
// one another into a single assistant message. A batch is dispatched as one
// unit — a tool that declares sequential execution (bash) still runs in order
// inside the batch, other tools may run concurrently — so batching saves model
// round trips without changing semantics, provided the calls do not need each
// other's output. It complements the explicit parallel_tool_calls request field
// by stating the preference in the prompt as well, which is what actually
// changes model behavior on gateways that ignore the field.
const parallelToolsGuide = "Batch independent tool calls: when you need several facts and none " +
	"depends on another call's result, request them together — emit multiple tool calls in one " +
	"assistant message, or chain shell commands with && inside one bash call — instead of one call " +
	"per turn. A batch costs one round trip; bash calls inside a batch still run in order. Never " +
	"batch a call whose arguments depend on an earlier call's output."

// taskGuide instructs the model on how to use the generic `task` tool (US-008,
// #458). The task tool dispatches an independent sub-agent that runs its own
// agent loop with a fresh context and returns its final report, so it is the
// mechanism for delegation and fan-out. The key affordance advertised here is
// that emitting MULTIPLE task calls in a single assistant message runs those
// sub-agents in parallel, letting skills like /graph achieve real concurrency.
const taskGuide = "When work splits into independent subtasks, delegate them with the task tool: each " +
	"task call dispatches an independent sub-agent that completes its subtask on a fresh context and " +
	"returns its final report. To fan out, emit MULTIPLE task calls in a single message — they run in " +
	"parallel. Optional model, provider, connection, and thinking_level fields run a sub-agent on a " +
	"different LLM than the parent. Give each a complete, self-contained prompt, since a sub-agent " +
	"shares none of this conversation's context. Do the work directly for a single, sequential, or trivial task."

// swarmGuide instructs the model on when and how to drive the `swarm` tool for
// multi-worker and multi-LLM coordination.
const swarmGuide = "When the user invokes /swarm or asks for multi-worker or multi-model collaboration, " +
	"use the swarm tool (actions: add, send, status, models, model, wait, kill, title, board). " +
	"Call action=\"models\" to inspect configured aliases, connections, and ready providers. " +
	"Pass model, models, connection, provider, or thinking_level to run workers on different LLMs, " +
	"and set workspace=\"worktree\" when parallel workers edit files."

// BuildSystemPrompt assembles the full system prompt from cfg: base instruction,
// environment block, then AGENTS.md files ordered general-to-specific from Root
// down to WorkingDir. Missing AGENTS.md files are skipped silently; only a
// present-but-unreadable file (a real I/O error other than not-exist) is
// reported.
func BuildSystemPrompt(cfg PromptConfig) (string, error) {
	base := cfg.BaseInstruction
	if base == "" {
		base = defaultBaseForTools(cfg.EnabledTools)
	}
	wd := cfg.WorkingDir
	if wd == "" {
		if cwd, err := os.Getwd(); err == nil {
			wd = cwd
		}
	}
	readFile := cfg.ReadFile
	if readFile == nil {
		readFile = os.ReadFile
	}

	var b strings.Builder
	b.WriteString(base)

	b.WriteString("\n\nEnvironment:\n")
	fmt.Fprintf(&b, "- Working directory: %s\n", wd)
	fmt.Fprintf(&b, "- OS: %s/%s", runtime.GOOS, runtime.GOARCH)

	dirs := agentsDirChain(cfg.Root, wd)
	for _, dir := range dirs {
		path := filepath.Join(dir, agentsFileName)
		data, err := readFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return "", fmt.Errorf("read %s: %w", path, err)
		}
		content := strings.TrimSpace(string(data))
		if content == "" {
			continue
		}
		fmt.Fprintf(&b, "\n\n# Project instructions (%s)\n%s", path, content)
	}

	// Appended instructions (--append-system-prompt) come last so they layer on
	// top of the base instruction, environment, and AGENTS.md. Each is separated
	// by a blank line; empty entries are skipped.
	for _, extra := range cfg.AppendInstructions {
		extra = strings.TrimSpace(extra)
		if extra == "" {
			continue
		}
		b.WriteString("\n\n")
		b.WriteString(extra)
	}

	// Advertise model-invocable skills last (progressive disclosure) when either
	// read or bash is available to load a skill's body on demand.
	if cfg.ReadToolAvailable {
		b.WriteString(FormatSkillsForPrompt(cfg.Skills))
	} else if cfg.BashToolAvailable {
		b.WriteString(FormatSkillsForPromptWithLoader(cfg.Skills, "bash"))
	}

	return b.String(), nil
}

// defaultBaseForTools builds the default base instruction filtered to guides
// whose corresponding tool is present in enabled. When enabled is nil, the full
// DefaultBaseInstruction is returned unchanged for backward compatibility.
func defaultBaseForTools(enabled []string) string {
	if enabled == nil {
		return DefaultBaseInstruction
	}
	set := make(map[string]struct{}, len(enabled))
	for _, n := range enabled {
		set[strings.ToLower(strings.TrimSpace(n))] = struct{}{}
	}
	parts := []string{coreBaseInstruction}
	if len(set) > 0 {
		// Any tool at all can be batched, so the guidance travels with the tool
		// set rather than with a specific tool name.
		parts = append(parts, parallelToolsGuide)
	}
	if _, ok := set["task"]; ok {
		parts = append(parts, taskGuide)
	}
	if _, ok := set["swarm"]; ok {
		parts = append(parts, swarmGuide)
	}
	return strings.Join(parts, "\n\n")
}

// agentsDirChain returns the directories whose AGENTS.md should be injected, in
// general-to-specific order (root first, working directory last). When root is
// empty or is not an ancestor of wd, only wd is returned. When wd is empty, the
// chain is empty.
func agentsDirChain(root, wd string) []string {
	if wd == "" {
		return nil
	}
	wd = filepath.Clean(wd)
	if root == "" {
		return []string{wd}
	}
	root = filepath.Clean(root)

	// Walk up from wd to root, collecting each directory, then reverse so the
	// root comes first (general → specific). If root is never reached, wd is not
	// under root, so fall back to wd alone.
	var up []string
	cur := wd
	for {
		up = append(up, cur)
		if cur == root {
			// Reverse in place: root-first.
			for i, j := 0, len(up)-1; i < j; i, j = i+1, j-1 {
				up[i], up[j] = up[j], up[i]
			}
			return up
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			// Reached filesystem root without hitting `root`: wd not under root.
			return []string{wd}
		}
		cur = parent
	}
}
