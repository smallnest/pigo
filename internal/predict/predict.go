// Package predict generates a likely next user prompt from the current
// conversation context. It makes one isolated provider request over a bounded
// transcript and returns a short plain-text prompt; it never mutates history.
package predict

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/provider"
)

const (
	// MaxChars is the maximum length of a predicted prompt in Unicode characters.
	MaxChars = 300
	// RequestTimeout bounds one prediction request.
	RequestTimeout = 30 * time.Second

	maxPromptChars   = 24000
	maxSummaryChars  = 4000
	maxUserChars     = 1200
	maxAssistantText = 1500
	maxToolCallChars = 400
	maxToolResult    = 600
	maxPredictTokens = 256
)

// ErrNothingToPredict is returned when there is no conversation content.
var ErrNothingToPredict = errors.New("predict: nothing to predict yet")

// Config carries the live request settings for prompt prediction.
type Config struct {
	Provider        provider.Provider
	Model           string
	APIKey          string
	MaxOutputTokens int
	ServiceTier     string
	// Style holds historical samples of the user's own writing — their durable
	// user/feedback memories and their past prompts (see CollectStyle). When
	// non-empty the predictor is told to mirror the user's tone; when empty the
	// request is byte-identical to the memory-less prompt.
	Style []string
}

const systemPrompt = `You predict the user's most likely next prompt in a coding-assistant conversation.
Read the conversation and infer what the user is most likely to ask or instruct next.
Return only the predicted next user prompt, without quotes, labels, explanation, or markdown.
Write in the same language as the conversation. Make it concise and directly usable as the user's next message.`

const instruction = `Predict the user's next message. Return only that message.`

// stylePromptSection is appended to the system prompt only when historical
// samples of the user's own writing were supplied (Config.Style). It scopes the
// samples to tone only: they steer HOW the prediction is written, never WHAT it
// says.
const stylePromptSection = `

The developer's own historical writing is given between <user_style> tags: their
recorded preferences and prompts they typed before. Mirror HOW they write —
language, wording, brevity, level of detail, punctuation, tone. Do not copy or
restate its content, and do not mention it in your answer.`

// Generate produces a predicted next user prompt from msgs without modifying msgs.
func Generate(ctx context.Context, cfg Config, msgs []agentcore.Message) (string, error) {
	if cfg.Provider == nil {
		return "", errors.New("predict: provider is required")
	}
	if strings.TrimSpace(cfg.Model) == "" {
		return "", errors.New("predict: model is required")
	}
	transcript := buildTranscript(msgs)
	if transcript == "" {
		return "", ErrNothingToPredict
	}
	maxTokens := maxPredictTokens
	if cfg.MaxOutputTokens > 0 && cfg.MaxOutputTokens < maxTokens {
		maxTokens = cfg.MaxOutputTokens
	}
	extra := map[string]any{"max_tokens": maxTokens}
	if cfg.ServiceTier != "" {
		extra["service_tier"] = cfg.ServiceTier
	}
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	prompt := systemPrompt
	userContent := "<conversation>\n" + transcript + "\n</conversation>\n\n" + instruction
	if style := buildStyleBlock(cfg.Style); style != "" {
		prompt += stylePromptSection
		userContent = "<user_style>\n" + style + "\n</user_style>\n\n" + userContent
	}
	stream, err := provider.StreamFnFromProvider(cfg.Provider)(streamCtx, cfg.Model, provider.LlmContext{
		SystemPrompt: prompt,
		Messages: agentcore.MessageList{
			agentcore.UserMessage{
				RoleField: agentcore.RoleUser,
				Content: agentcore.ContentList{agentcore.NewTextContent(
					userContent,
				)},
			},
		},
	}, provider.StreamConfig{
		APIKey:        cfg.APIKey,
		ThinkingLevel: agentcore.ThinkingOff,
		Extra:         extra,
	})
	if err != nil {
		return "", fmt.Errorf("predict: build stream: %w", err)
	}
	for range stream.Events() {
	}
	final, resErr := stream.Result(streamCtx)
	if resErr != nil {
		return "", fmt.Errorf("predict: stream: %w", resErr)
	}
	switch final.StopReason {
	case agentcore.StopReasonAborted:
		return "", fmt.Errorf("predict: aborted: %s", final.ErrorMessage)
	case agentcore.StopReasonError:
		return "", fmt.Errorf("predict: failed: %s", final.ErrorMessage)
	}
	text := Normalize(textOf(final.Content))
	if text == "" {
		return "", errors.New("predict: produced empty output")
	}
	return text, nil
}

// Normalize turns arbitrary model output into a single plain-text prompt no
// longer than MaxChars Unicode characters.
func Normalize(text string) string {
	text = strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	if text == "" {
		return ""
	}
	for {
		lower := strings.ToLower(text)
		trimmed := text
		for _, prefix := range []string{"predicted prompt:", "next prompt:", "prediction:", "user prompt:", "prompt:"} {
			if strings.HasPrefix(lower, prefix) {
				trimmed = strings.TrimSpace(text[len(prefix):])
				break
			}
		}
		trimmed = strings.TrimSpace(strings.Trim(trimmed, `"'`))
		if trimmed == text {
			break
		}
		text = trimmed
		if text == "" {
			return ""
		}
	}
	return truncateRunes(text, MaxChars)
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
	if len(entries) == 0 && summary == "" {
		return ""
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
		n := utf8.RuneCountInString(entries[i])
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
