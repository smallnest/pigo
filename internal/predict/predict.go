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

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/digest"
	"github.com/smallnest/pigo/internal/provider"
)

const (
	// MaxChars is the maximum length of a predicted prompt in Unicode characters.
	MaxChars = 300
	// RequestTimeout bounds one prediction request.
	RequestTimeout = 30 * time.Second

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
	transcript := digest.BuildTranscript(msgs)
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
	text := Normalize(digest.TextOf(final.Content))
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
	return digest.TruncateRunes(text, MaxChars)
}
