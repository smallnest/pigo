// Package hooks implements pigo's user-extensible lifecycle hook system: a
// config-driven way to run shell commands at agent lifecycle points (tool
// calls, prompt submission, session start/end, etc.) without writing Go or
// compiling a plugin. It is a leaf package depending only on the standard
// library, so it can be composed into the runtime/cli layers without creating
// an import cycle.
//
// This file defines the configuration types and their validation. A hook is
// either a single shell command (type "command"), a single LLM completion that
// answers with a decision JSON (type "prompt"), or a sub-agent run that can use
// tools to reach a decision (type "agent"). A matcher binds a group of hooks to
// an event (and, for tool events, a tool-name pattern); a HookSet maps each
// event type to its matchers. The types carry JSON and TOML tags so they can
// live directly in the layered config.json and in config.toml.
package hooks

import (
	"errors"
	"fmt"
	"io"
	"strings"
)

// DefaultTimeoutSeconds is the per-hook execution timeout when HookConfig.Timeout
// is nil (FR-11). A slow or hung hook is killed after this many seconds and
// treated as a failure (fail-open for blocking hooks).
const DefaultTimeoutSeconds = 60

// Hook types. "command" runs a shell command and is the default when Type is
// empty; "prompt" asks a model to evaluate the event and answer with a decision
// JSON; "agent" spawns a sub-agent that may use tools before answering with the
// same decision JSON.
const (
	CommandType = "command"
	PromptType  = "prompt"
	AgentType   = "agent"
)

// EventTypes lists the lifecycle hook events in canonical display order. It is
// used by /hooks and validation so a newly added event is added in one place.
var EventTypes = []string{
	"PreToolUse",
	"PostToolUse",
	"UserPromptSubmit",
	"Stop",
	"SubagentStop",
	"SessionStart",
	"SessionEnd",
	"PreCompact",
	"Notification",
}

// HookConfig is a single hook: a shell command, or a model-backed prompt/agent
// evaluation. Command is required for "command" hooks; Prompt is required for
// "prompt" and "agent" hooks.
type HookConfig struct {
	Type    string `json:"type" toml:"type"`                           // "command" (default) | "prompt" | "agent"
	Command string `json:"command,omitempty" toml:"command,omitempty"` // handed to the system shell (type command)
	Prompt  string `json:"prompt,omitempty" toml:"prompt,omitempty"`   // instruction for the model (type prompt/agent)
	Timeout *int   `json:"timeout,omitempty" toml:"timeout,omitempty"` // seconds; nil = DefaultTimeoutSeconds
}

// HookMatcherConfig binds a group of hooks to a matcher. An empty (or "*")
// matcher applies to every trigger of the event; otherwise it is matched
// against the tool name (see matcher.go).
type HookMatcherConfig struct {
	Matcher string       `json:"matcher,omitempty" toml:"matcher,omitempty"`
	Hooks   []HookConfig `json:"hooks" toml:"hooks"`
}

// HookSet maps an event type (e.g. "PreToolUse") to its matcher list. It is
// the shape stored in a ConfigLayer and in the resolved Config.
type HookSet map[string][]HookMatcherConfig

// EffectiveType returns the hook's type, treating an empty type as "command"
// for convenience (the historical default).
func (h HookConfig) EffectiveType() string {
	t := strings.ToLower(strings.TrimSpace(h.Type))
	if t == "" {
		return CommandType
	}
	return t
}

// TimeoutSeconds returns the effective timeout for the hook: its own Timeout
// when set to a positive value, otherwise DefaultTimeoutSeconds. A non-positive
// override is ignored so a misconfigured 0/negative value cannot disable the
// timeout guard.
func (h HookConfig) TimeoutSeconds() int {
	if h.Timeout != nil && *h.Timeout > 0 {
		return *h.Timeout
	}
	return DefaultTimeoutSeconds
}

// Validate reports whether the hook is well-formed: the type must be command,
// prompt, or agent; a command hook needs a non-empty command and a prompt/agent
// hook needs a non-empty prompt. An invalid hook is rejected at load time and
// skipped with a warning rather than executed.
func (h HookConfig) Validate() error {
	switch h.EffectiveType() {
	case CommandType:
		if strings.TrimSpace(h.Command) == "" {
			return errors.New("hook command must not be empty")
		}
	case PromptType, AgentType:
		if strings.TrimSpace(h.Prompt) == "" {
			return fmt.Errorf("hook type %q requires a non-empty prompt", h.EffectiveType())
		}
	default:
		return fmt.Errorf("hook type must be \"command\", \"prompt\", or \"agent\" (got %q)", h.Type)
	}
	return nil
}

// warnf writes a formatted warning to w when w is non-nil. Hook failures and
// misconfigurations are surfaced this way (mirroring plugin.EventNotifier's
// warnLog) so a bad hook never interrupts the agent.
func warnf(w io.Writer, format string, args ...any) {
	if w == nil {
		return
	}
	fmt.Fprintf(w, format, args...)
}
