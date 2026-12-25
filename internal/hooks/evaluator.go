// This file defines the Evaluator seam for model-backed hooks (type "prompt"
// and "agent") and the parser that turns a model's answer into a HookOutput.
//
// The hooks package stays a leaf: it never imports a provider or a runtime, so
// the actual model call is supplied from above (cli/run wires an Evaluator that
// runs a single completion for "prompt" hooks and a sub-agent for "agent"
// hooks). When no Evaluator is installed, a prompt/agent hook is skipped with a
// warning — the same fail-open policy command hooks follow on an execution
// failure.
package hooks

import (
	"context"
	"encoding/json"
	"strings"
)

// Evaluator runs a model-backed hook: given the hook configuration and the
// event payload, it returns the decision the model produced. Implementations
// live outside this package (cli/run) so hooks remains dependency-free.
type Evaluator interface {
	Evaluate(ctx context.Context, h HookConfig, input HookInput) (HookOutput, error)
}

// dispatchesModelBacked reports whether a hook's type needs the Evaluator
// rather than the shell Runner.
func dispatchesModelBacked(h HookConfig) bool {
	switch h.EffectiveType() {
	case PromptType, AgentType:
		return true
	default:
		return false
	}
}

// ParseModelOutput extracts a HookOutput from a model's raw text answer. A
// model often wraps the JSON in a ```json fence or adds a sentence of prose
// around it, so we (1) try the whole body as JSON, (2) strip a fenced code
// block, and (3) scan for the first balanced top-level JSON object. A body with
// no decodable object is a no-op (ok=false), matching parseHookOutput's
// treatment of non-JSON command output.
func ParseModelOutput(text string) (HookOutput, bool) {
	if out, ok := parseHookOutput([]byte(text)); ok {
		return out, true
	}
	if stripped, ok := stripCodeFence(text); ok {
		if out, ok := parseHookOutput([]byte(stripped)); ok {
			return out, true
		}
	}
	if obj, ok := firstJSONObject(text); ok {
		return parseHookOutput([]byte(obj))
	}
	return HookOutput{}, false
}

// stripCodeFence unwraps the first ```...``` block in text (with an optional
// language tag such as ```json), returning its inner body.
func stripCodeFence(text string) (string, bool) {
	start := strings.Index(text, "```")
	if start < 0 {
		return "", false
	}
	rest := text[start+3:]
	// Skip the language tag line up to the first newline.
	if nl := strings.IndexAny(rest, "\r\n"); nl >= 0 {
		rest = rest[nl+1:]
	}
	end := strings.Index(rest, "```")
	if end < 0 {
		return "", false
	}
	return strings.TrimSpace(rest[:end]), true
}

// firstJSONObject returns the first balanced {...} object in text, respecting
// JSON string literals and escapes so braces inside strings do not unbalance
// the scan.
func firstJSONObject(text string) (string, bool) {
	start := strings.IndexByte(text, '{')
	if start < 0 {
		return "", false
	}
	depth := 0
	inString := false
	escaped := false
	for i := start; i < len(text); i++ {
		c := text[i]
		if inString {
			if escaped {
				escaped = false
				continue
			}
			switch c {
			case '\\':
				escaped = true
			case '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return text[start : i+1], true
			}
		}
	}
	return "", false
}

// MarshalHookInput renders the event payload as the single-line JSON a model
// backed hook embeds in its instruction (the same document a command hook
// receives on stdin), keeping the two hook kinds observable-equivalent.
func MarshalHookInput(input HookInput) string {
	b, err := json.Marshal(input)
	if err != nil {
		return "{}"
	}
	return string(b)
}
