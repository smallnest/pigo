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
	"github.com/smallnest/pigo/internal/digest"
	"github.com/smallnest/pigo/internal/provider"
)

const (
	// MaxChars is the maximum length of a recap in Unicode characters.
	MaxChars = 400
	// MinAutoTurns is the minimum number of completed user turns before an
	// automatic recap may be generated. One completed turn is enough: the first
	// return to a fresh session is exactly when a recap is most useful.
	MinAutoTurns = 1
	// RequestTimeout bounds one recap request. A recap runs off the interactive
	// path, so it can afford a long tail for slow reasoning models rather than
	// giving up on the first stall; the caller's context still cancels it (Ctrl-C
	// in the REPL, quit in the TUI).
	RequestTimeout = 3 * time.Minute

	// maxRecapTokens caps a non-reasoning reply. A recap is a one-line summary,
	// so anything beyond this is model noise.
	maxRecapTokens = 512
	// maxRecapReasoningTokens caps a reasoning model's reply instead. Such
	// models spend output tokens on a hidden reasoning channel that
	// ThinkingOff does not disable on every gateway, so a 512 cap can be
	// consumed entirely by reasoning and yield an empty recap.
	maxRecapReasoningTokens = 4096
)

// Sentinel errors callers branch on. None carry the "recap:" prefix: callers
// render their own label, so a prefixed error would print it twice.
var (
	// ErrNothingToRecap is returned when there is no conversation content to
	// summarize.
	ErrNothingToRecap = errors.New("nothing to recap yet")
	// ErrEmptyOutput is returned when the model replied with no usable text.
	ErrEmptyOutput = errors.New("produced empty output")
	// ErrTruncated is returned when the model hit its output cap before
	// emitting any text (typical of a reasoning model whose budget was spent on
	// the hidden reasoning channel).
	ErrTruncated = errors.New("output truncated before a recap was produced")
)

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
		return "", errors.New("provider is required")
	}
	if strings.TrimSpace(cfg.Model) == "" {
		return "", errors.New("model is required")
	}

	transcript := digest.BuildTranscript(msgs)
	if transcript == "" {
		return "", ErrNothingToRecap
	}

	maxTokens := maxRecapTokens
	if provider.ReasoningModel(cfg.Model) {
		maxTokens = maxRecapReasoningTokens
	}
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
		return "", fmt.Errorf("build stream: %w", err)
	}

	for range stream.Events() {
	}
	final, resErr := stream.Result(streamCtx)
	if resErr != nil {
		return "", fmt.Errorf("stream: %w", resErr)
	}
	switch final.StopReason {
	case agentcore.StopReasonAborted:
		return "", fmt.Errorf("aborted: %s", final.ErrorMessage)
	case agentcore.StopReasonError:
		return "", fmt.Errorf("failed: %s", final.ErrorMessage)
	}

	text := Normalize(digest.TextOf(final.Content))
	if text == "" {
		if final.StopReason == agentcore.StopReasonLength {
			return "", ErrTruncated
		}
		return "", ErrEmptyOutput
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
	return digest.TruncateRunes(text, MaxChars)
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
