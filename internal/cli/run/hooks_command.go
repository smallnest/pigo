// This file provides the /hooks slash command: it resolves the effective hook
// set through the same trust-gated layer chain the drivers use and prints what
// will actually fire, with the source each hook came from. It is the
// discoverability half of the hook system — without it a hook configured in one
// of three files (global config.json, global config.toml, project
// config.json) is hard to debug when it does not fire as expected.
package run

import (
	"fmt"
	"sort"
	"strings"

	"github.com/smallnest/pigo/internal/hooks"
	"github.com/smallnest/pigo/internal/runtime"
)

// RegisterHooksCommand installs the /hooks built-in on reg, resolved against
// cwd and the directory's trust state (project-layer hooks are hidden when the
// directory is untrusted, matching ResolveHookSet). A nil reg is a no-op.
func RegisterHooksCommand(reg *runtime.SlashRegistry, cwd string, trusted bool) {
	if reg == nil {
		return
	}
	reg.AddBuiltin(runtime.SlashCommand{
		Name:         "hooks",
		ArgumentHint: "[event|text]",
		Description:  "list the effective lifecycle hooks and where they come from",
		Action: func(args string) string {
			return FormatHooksReport(cwd, trusted, args)
		},
	})
}

// FormatHooksReport renders the effective hooks for cwd as a human-readable
// report. filter (optional) narrows the report to hooks whose event type,
// matcher, hook type, command/prompt text, or source contains it
// (case-insensitively). A resolution error is returned as the report text
// rather than panicking, since a slash command must always print something.
func FormatHooksReport(cwd string, trusted bool, filter string) string {
	layers, err := ResolveHookLayers(cwd, trusted)
	if err != nil {
		return fmt.Sprintf("hooks: %v", err)
	}
	lines := formatHookLines(layers, filter)
	if len(lines) == 0 {
		if strings.TrimSpace(filter) != "" {
			return fmt.Sprintf("No hooks match %q.", strings.TrimSpace(filter))
		}
		return "No hooks configured.\nConfigure hooks under [hooks] in config.toml or a \"hooks\" object in ~/.pigo/config.json (project hooks in ./.pigo/config.json apply only in a trusted directory)."
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Effective hooks (%d):\n", len(lines))
	for _, line := range lines {
		b.WriteString("  ")
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}

// formatHookLines flattens the layers into one display line per hook, ordered
// by the canonical EventTypes order (unknown event types after, sorted) so the
// report is deterministic for a given config.
func formatHookLines(layers []HookLayer, filter string) []string {
	needle := strings.ToLower(strings.TrimSpace(filter))
	order := hookEventOrder()

	type entry struct {
		event string
		line  string
	}
	var entries []entry
	for _, layer := range layers {
		for eventType, matchers := range layer.Hooks {
			for _, m := range matchers {
				for _, h := range m.Hooks {
					line := formatHookLine(eventType, m.Matcher, h, layer.Source)
					if !hookMatchesFilter(needle, eventType, m.Matcher, h, layer.Source) {
						continue
					}
					entries = append(entries, entry{event: eventType, line: line})
				}
			}
		}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		return order[entries[i].event] < order[entries[j].event]
	})
	lines := make([]string, 0, len(entries))
	for _, e := range entries {
		lines = append(lines, e.line)
	}
	return lines
}

// hookEventOrder ranks event types by their canonical order in
// hooks.EventTypes, giving unknown events a rank past the known ones.
func hookEventOrder() map[string]int {
	order := make(map[string]int, len(hooks.EventTypes))
	for i, ev := range hooks.EventTypes {
		order[ev] = i
	}
	return order
}

// formatHookLine renders one hook as:
//
//	PreToolUse [matcher=bash|write] command (5s): echo hi — from global config.toml
//
// The command or prompt body is collapsed to a single line and truncated so a
// long hook cannot flood the transcript.
func formatHookLine(eventType, matcher string, h hooks.HookConfig, source string) string {
	var b strings.Builder
	b.WriteString(eventType)
	if m := strings.TrimSpace(matcher); m != "" && m != "*" {
		fmt.Fprintf(&b, " [matcher=%s]", m)
	}
	fmt.Fprintf(&b, " %s (%ds)", h.EffectiveType(), h.TimeoutSeconds())
	body := h.Command
	if h.EffectiveType() != hooks.CommandType {
		body = h.Prompt
	}
	if b2 := compactOneLine(body, 80); b2 != "" {
		b.WriteString(": ")
		b.WriteString(b2)
	}
	if source != "" {
		b.WriteString(" — from ")
		b.WriteString(source)
	}
	return b.String()
}

// hookMatchesFilter reports whether a hook contains needle in any of its
// user-visible fields. An empty needle matches everything.
func hookMatchesFilter(needle, eventType, matcher string, h hooks.HookConfig, source string) bool {
	if needle == "" {
		return true
	}
	for _, field := range []string{eventType, matcher, h.EffectiveType(), h.Command, h.Prompt, source} {
		if strings.Contains(strings.ToLower(field), needle) {
			return true
		}
	}
	return false
}

// compactOneLine collapses whitespace runs to single spaces and truncates the
// result to maxRunes (with an ellipsis), so a multi-line hook body stays one
// readable row.
func compactOneLine(s string, maxRunes int) string {
	fields := strings.Fields(s)
	compact := strings.Join(fields, " ")
	if maxRunes > 0 {
		runes := []rune(compact)
		if len(runes) > maxRunes {
			return string(runes[:maxRunes]) + "…"
		}
	}
	return compact
}
