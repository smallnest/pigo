// Package digest renders a bounded, plain-text digest of a conversation for
// isolated utility requests (session recap, next-prompt prediction).
//
// Both callers send the digest as the single user turn of a one-shot provider
// request, so the rendering must stay compact and deterministic: each message
// is clipped to a per-role budget, the oldest entries are dropped first, and a
// compaction summary (when present) always leads the digest. Nothing here
// mutates the message list.
package digest

import (
	"strings"

	"github.com/smallnest/pigo/internal/agentcore"
)

const (
	// MaxPromptChars bounds the whole digest in Unicode characters.
	MaxPromptChars = 24000
	// MaxSummaryChars bounds the leading compaction summary.
	MaxSummaryChars = 4000
	// MaxUserChars bounds one user message.
	MaxUserChars = 1200
	// MaxAssistantText bounds the visible text of one assistant message.
	MaxAssistantText = 1500
	// MaxToolCallChars bounds the rendered tool-call line of one assistant
	// message (each argument is additionally clipped to half of it).
	MaxToolCallChars = 400
	// MaxToolResult bounds one tool-result message.
	MaxToolResult = 600
)

// BuildTranscript renders msgs into a bounded digest, or "" when the
// conversation carries no renderable content.
func BuildTranscript(msgs []agentcore.Message) string {
	var entries []string
	summary := ""
	for _, msg := range msgs {
		switch m := msg.(type) {
		case agentcore.CompactionMessage:
			if summary == "" {
				summary = TruncateRunes(strings.Join(strings.Fields(m.Summary), " "), MaxSummaryChars)
			}
		case agentcore.UserMessage:
			if text := TruncateRunes(TextOf(m.Content), MaxUserChars); text != "" {
				entries = append(entries, "[User]: "+text)
			}
		case agentcore.AssistantMessage:
			if text := TruncateRunes(TextOf(m.Content), MaxAssistantText); text != "" {
				entries = append(entries, "[Assistant]: "+text)
			}
			if calls := formatToolCalls(m); calls != "" {
				entries = append(entries, "[Assistant tool calls]: "+calls)
			}
		case agentcore.ToolResultMessage:
			if text := TruncateRunes(TextOf(m.Content), MaxToolResult); text != "" {
				entries = append(entries, "[Tool result]: "+text)
			}
		}
	}
	if len(entries) == 0 && summary == "" {
		return ""
	}

	budget := MaxPromptChars
	if summary != "" {
		budget -= len([]rune("[Compaction summary]: ")) + len([]rune(summary)) + len([]rune("\n\n"))
		if budget < MaxUserChars {
			budget = MaxUserChars
		}
	}

	// Keep the newest entries that still fit; the tail is what a returning user
	// most needs to reorient.
	kept := make([]string, 0, len(entries))
	used := 0
	for i := len(entries) - 1; i >= 0; i-- {
		n := len([]rune(entries[i]))
		if len(kept) > 0 {
			n += len([]rune("\n\n"))
		}
		if used+n > budget && len(kept) > 0 {
			break
		}
		kept = append(kept, entries[i])
		used += n
	}
	for i, j := 0, len(kept)-1; i < j; i, j = i+1, j-1 {
		kept[i], kept[j] = kept[j], kept[i]
	}

	parts := make([]string, 0, len(kept)+1)
	if summary != "" {
		parts = append(parts, "[Compaction summary]: "+summary)
	}
	parts = append(parts, kept...)
	return strings.Join(parts, "\n\n")
}

// TextOf concatenates the text blocks of a content list, trimmed.
func TextOf(content agentcore.ContentList) string {
	var b strings.Builder
	for _, c := range content {
		if t, ok := c.(agentcore.TextContent); ok {
			b.WriteString(t.Text)
		}
	}
	return strings.TrimSpace(b.String())
}

// TruncateRunes clips s to at most max Unicode characters, marking a clip with
// an ellipsis. A non-positive max yields "".
func TruncateRunes(s string, max int) string {
	if max <= 0 || s == "" {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	if max == 1 {
		return "…"
	}
	return string(runes[:max-1]) + "…"
}

func formatToolCalls(m agentcore.AssistantMessage) string {
	calls := m.ToolCalls()
	if len(calls) == 0 {
		return ""
	}
	parts := make([]string, 0, len(calls))
	for _, c := range calls {
		arg := TruncateRunes(strings.Join(strings.Fields(string(c.Arguments)), " "), MaxToolCallChars/2)
		if arg == "" {
			parts = append(parts, c.Name)
		} else {
			parts = append(parts, c.Name+"("+arg+")")
		}
	}
	return TruncateRunes(strings.Join(parts, "; "), MaxToolCallChars)
}
