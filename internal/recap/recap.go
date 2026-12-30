// Package recap generates concise, one-line session recaps.
//
// A recap is an orientation aid for a user returning to a session. Unlike
// compaction it never rewrites the conversation or persists anything: it makes
// one isolated provider request over a bounded transcript and returns a short
// plain-text summary.
package recap

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/provider"
)

const (
	// MaxChars is the maximum length of a recap in Unicode characters.
	MaxChars = 400
	// MinAutoTurns is the minimum number of completed user turns before an
	// automatic recap may be generated. One completed turn is enough: the first
	// return to a fresh session is exactly when a recap is most useful.
	MinAutoTurns = 1
	// RequestTimeout bounds one recap request.
	RequestTimeout = 60 * time.Second

	maxPromptChars   = 24000
	maxSummaryChars  = 4000
	maxUserChars     = 1200
	maxAssistantText = 1500
	maxToolCallChars = 400
	maxToolResult    = 600
	maxRecapTokens   = 512
)

// ErrNothingToRecap is returned when there is no conversation content to
// summarize.
var ErrNothingToRecap = errors.New("recap: nothing to recap yet")

// Config carries the live request settings for a recap.
type Config struct {
	Provider        provider.Provider
	Model           string
	APIKey          string
	MaxOutputTokens int
	ServiceTier     string
}

const systemPrompt = `You write concise session recaps for a user returning to a coding assistant.
Read the conversation and produce one plain-text line that helps the user reorient.
Do not continue the conversation, answer open questions, call tools, or use markdown.
Return only the recap, with no "Recap:" prefix.`

const instruction = `Write one plain-text line under 400 characters in the same language as the conversation.
Say what the session is working on, the most important progress or current state, and the next step.
Do not invent anything that is not supported by the conversation.`

// Generate produces a one-line recap of msgs without modifying msgs.
func Generate(ctx context.Context, cfg Config, msgs []agentcore.Message) (string, error) {
	if cfg.Provider == nil {
		return "", errors.New("recap: provider is required")
	}
	if strings.TrimSpace(cfg.Model) == "" {
		return "", errors.New("recap: model is required")
	}

	transcript := buildTranscript(msgs)
	if transcript == "" {
		return "", ErrNothingToRecap
	}

	maxTokens := maxRecapTokens
	if cfg.MaxOutputTokens > 0 && cfg.MaxOutputTokens < maxTokens {
		maxTokens = cfg.MaxOutputTokens
	}
	extra := map[string]any{"max_tokens": maxTokens}
	if cfg.ServiceTier != "" {
		extra["service_tier"] = cfg.ServiceTier
	}

	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := provider.StreamFnFromProvider(cfg.Provider)(streamCtx, cfg.Model, provider.LlmContext{
		SystemPrompt: systemPrompt,
		Messages: agentcore.MessageList{
			agentcore.UserMessage{
				RoleField: agentcore.RoleUser,
				Content: agentcore.ContentList{agentcore.NewTextContent(
					"<conversation>\n" + transcript + "\n</conversation>\n\n" + instruction,
				)},
			},
		},
	}, provider.StreamConfig{
		APIKey: cfg.APIKey,
		// A recap is a short utility response. Keeping thinking off makes the
		// output cap enforceable on providers that raise max_tokens above a
		// thinking budget.
		ThinkingLevel: agentcore.ThinkingOff,
		Extra:         extra,
	})
	if err != nil {
		return "", fmt.Errorf("recap: build stream: %w", err)
	}

	for range stream.Events() {
	}
	final, resErr := stream.Result(streamCtx)
	if resErr != nil {
		return "", fmt.Errorf("recap: stream: %w", resErr)
	}
	switch final.StopReason {
	case agentcore.StopReasonAborted:
		return "", fmt.Errorf("recap: aborted: %s", final.ErrorMessage)
	case agentcore.StopReasonError:
		return "", fmt.Errorf("recap: failed: %s", final.ErrorMessage)
	}

	text := Normalize(textOf(final.Content))
	if text == "" {
		return "", errors.New("recap: produced empty output")
	}
	return text, nil
}

// Normalize turns arbitrary model output into a single plain-text line no
// longer than MaxChars Unicode characters.
func Normalize(text string) string {
	text = strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	if text == "" {
		return ""
	}
	lower := strings.ToLower(text)
	for _, prefix := range []string{"session recap:", "session recap -", "recap:", "recap -"} {
		if strings.HasPrefix(lower, prefix) {
			text = strings.TrimSpace(text[len(prefix):])
			lower = strings.ToLower(text)
		}
	}
	if text == "" {
		return ""
	}
	return truncateRunes(text, MaxChars)
}

// TurnCount counts user turns that have at least one assistant response.
func TurnCount(msgs []agentcore.Message) int {
	turns := 0
	awaitingReply := false
	for _, msg := range msgs {
		switch m := msg.(type) {
		case agentcore.UserMessage:
			awaitingReply = true
		case agentcore.AssistantMessage:
			if !awaitingReply {
				continue
			}
			switch m.StopReason {
			case agentcore.StopReasonToolUse:
				// Tool use is an intermediate assistant message; wait for the
				// terminal reply before counting the turn.
			case agentcore.StopReasonError, agentcore.StopReasonAborted:
				awaitingReply = false
			default:
				turns++
				awaitingReply = false
			}
		}
	}
	return turns
}

// EligibleForAuto reports whether msgs has enough completed turns for an
// automatic recap.
func EligibleForAuto(msgs []agentcore.Message) bool {
	return TurnCount(msgs) >= MinAutoTurns
}

func buildTranscript(msgs []agentcore.Message) string {
	var entries []string
	summary := ""
	for _, msg := range msgs {
		switch m := msg.(type) {
		case agentcore.CompactionMessage:
			if summary == "" {
				summary = truncateRunes(strings.Join(strings.Fields(m.Summary), " "), maxSummaryChars)
			}
		case agentcore.UserMessage:
			if text := truncateRunes(textOf(m.Content), maxUserChars); text != "" {
				entries = append(entries, "[User]: "+text)
			}
		case agentcore.AssistantMessage:
			if text := truncateRunes(textOf(m.Content), maxAssistantText); text != "" {
				entries = append(entries, "[Assistant]: "+text)
			}
			if calls := formatToolCalls(m); calls != "" {
				entries = append(entries, "[Assistant tool calls]: "+calls)
			}
		case agentcore.ToolResultMessage:
			if text := truncateRunes(textOf(m.Content), maxToolResult); text != "" {
				entries = append(entries, "[Tool result]: "+text)
			}
		}
	}

	budget := maxPromptChars
	if summary != "" {
		budget -= len([]rune("[Compaction summary]: ")) + len([]rune(summary)) + len([]rune("\n\n"))
		if budget < maxUserChars {
			budget = maxUserChars
		}
	}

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

func textOf(content agentcore.ContentList) string {
	var b strings.Builder
	for _, c := range content {
		if t, ok := c.(agentcore.TextContent); ok {
			b.WriteString(t.Text)
		}
	}
	return strings.TrimSpace(b.String())
}

func formatToolCalls(m agentcore.AssistantMessage) string {
	calls := m.ToolCalls()
	if len(calls) == 0 {
		return ""
	}
	parts := make([]string, 0, len(calls))
	for _, c := range calls {
		arg := truncateRunes(strings.Join(strings.Fields(string(c.Arguments)), " "), maxToolCallChars/2)
		if arg == "" {
			parts = append(parts, c.Name)
		} else {
			parts = append(parts, c.Name+"("+arg+")")
		}
	}
	return truncateRunes(strings.Join(parts, "; "), maxToolCallChars)
}

func truncateRunes(s string, max int) string {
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
