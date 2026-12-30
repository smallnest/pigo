// This file implements the "tone mimicking" half of next-prompt prediction:
// instead of guessing the user's wording from the live conversation alone, the
// predictor reads the user's historical memory — their durable user/feedback
// memories and their own past prompts in the current project — and mirrors how
// they write (language, brevity, level of detail, punctuation, tone).
//
// The deterministic half lives here: gathering bounded samples from the memory
// index and the session store, stripping FTS highlight markers, deduping and
// budgeting them into a `<user_style>` block. The semantic half is the model,
// instructed by stylePromptSection in predict.go. Every source is optional and
// fail-open: a nil or erroring source contributes nothing, so prediction still
// works (with no tone hint) when memory or sessions are unavailable — matching
// the feature's fail-open contract.

package predict

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/digest"
	"github.com/smallnest/pigo/internal/memory"
	"github.com/smallnest/pigo/internal/session"
)

const (
	// maxStyleChars bounds the whole historical-tone block fed to the model.
	maxStyleChars = 1200
	// maxStyleSampleChars bounds a single sample so one long prompt cannot
	// crowd out the rest.
	maxStyleSampleChars = 240
	// maxStyleSamples bounds how many samples survive dedupe/budgeting.
	maxStyleSamples = 8
	// defaultStyleMemoryLimit is the per-type hit count fetched from the
	// memory index.
	defaultStyleMemoryLimit = 4
	// defaultStyleSessionLimit is how many past sessions are mined for the
	// user's own prompts, and how many prompts are taken from each.
	defaultStyleSessionLimit = 3
	styleUserPromptsPerSess  = 2
)

// MemorySearcher is the read-only slice of *memory.Store used to gather tone
// evidence from durable memory entries. *memory.Store satisfies it.
type MemorySearcher interface {
	Search(query string, opts memory.SearchOptions) ([]memory.SearchResult, error)
}

// SessionSource is the read-only view of the session store used to mine the
// user's own past prompts. *session.Store satisfies it.
type SessionSource interface {
	List() ([]session.SessionHeader, error)
	Load(id string) (session.SessionHeader, agentcore.MessageList, error)
}

// StyleSources are the historical-memory sources for tone mimicking. Every
// field is optional; an empty StyleSources yields no samples.
type StyleSources struct {
	// Memory indexes the persistent memory library (user/feedback entries).
	Memory MemorySearcher
	// Sessions holds past sessions; only those attributed to ProjectDir are
	// mined, and CurrentSessionID is skipped (its prompts are in the live
	// conversation already).
	Sessions         SessionSource
	ProjectDir       string
	CurrentSessionID string
	// MemoryLimit / SessionLimit override the defaults when positive.
	MemoryLimit  int
	SessionLimit int
}

// CollectStyle gathers a bounded set of historical samples of the user's own
// writing: first their durable user/feedback memories matching the current
// topic, then the prompts they typed in recent sessions of this project. It
// never returns an error: a nil source, a failed search or an unreadable
// session is silently skipped so prediction degrades to the no-style prompt.
func CollectStyle(ctx context.Context, src StyleSources, msgs agentcore.MessageList) []string {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil
	}
	var samples []string
	samples = append(samples, styleMemorySamples(src, msgs)...)
	samples = append(samples, styleSessionSamples(src)...)
	return samples
}

// styleMemorySamples searches the memory index for user/feedback entries
// related to the user's latest request and returns their bodies (as FTS
// snippets, highlight markers stripped). Those entries record durable
// preferences — often explicit style instructions — which are the strongest
// written evidence of how the user wants the agent to talk.
func styleMemorySamples(src StyleSources, msgs agentcore.MessageList) []string {
	if src.Memory == nil {
		return nil
	}
	query := lastUserText(msgs)
	if strings.TrimSpace(query) == "" {
		return nil
	}
	limit := src.MemoryLimit
	if limit <= 0 {
		limit = defaultStyleMemoryLimit
	}
	var out []string
	for _, typ := range []memory.Type{memory.TypeUser, memory.TypeFeedback} {
		results, err := src.Memory.Search(query, memory.SearchOptions{
			Type:           string(typ),
			Limit:          limit,
			ReconcileFirst: true,
			// Reading memory to steer a prediction must not inflate recall
			// stats (which the dream prune pass treats as a keep signal).
			NoRecordRecall: true,
		})
		if err != nil {
			continue // fail-open: one failing search does not abort the rest
		}
		// Store.Search already returns hits best-first; no re-sorting needed.
		for _, r := range results {
			if s := cleanSnippet(r.Snippet); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

// styleSessionSamples mines the user's own prompts from the most recent past
// sessions attributed to the same project. Unlike memory entries — which are
// written by the agent about the user — these are verbatim user utterances, so
// they capture actual phrasing and punctuation.
func styleSessionSamples(src StyleSources) []string {
	if src.Sessions == nil || strings.TrimSpace(src.ProjectDir) == "" {
		return nil
	}
	headers, err := src.Sessions.List()
	if err != nil {
		return nil
	}
	limit := src.SessionLimit
	if limit <= 0 {
		limit = defaultStyleSessionLimit
	}
	var out []string
	picked := 0
	for _, h := range headers {
		if picked >= limit {
			break
		}
		if h.ID == src.CurrentSessionID || !h.MatchesProject(src.ProjectDir) {
			continue
		}
		_, sessionMsgs, err := src.Sessions.Load(h.ID)
		if err != nil {
			continue
		}
		picked++
		perSession := 0
		for i := len(sessionMsgs) - 1; i >= 0 && perSession < styleUserPromptsPerSess; i-- {
			um, ok := sessionMsgs[i].(agentcore.UserMessage)
			if !ok {
				continue
			}
			text := agentcore.ContentToText(um.Content)
			if strings.TrimSpace(text) == "" || strings.Contains(text, "<system-reminder>") {
				continue
			}
			out = append(out, text)
			perSession++
		}
	}
	return out
}

// buildStyleBlock renders samples into the budgeted, deduped block that is fed
// to the model. It returns "" when nothing usable remains, in which case the
// prompt is byte-identical to the memory-less prompt.
func buildStyleBlock(samples []string) string {
	seen := make(map[string]bool, len(samples))
	var lines []string
	used := 0
	for _, raw := range samples {
		text := digest.TruncateRunes(oneLine(raw), maxStyleSampleChars)
		if text == "" || seen[text] {
			continue
		}
		seen[text] = true
		line := "- " + text
		n := utf8.RuneCountInString(line) + 1 // + newline
		if used+n > maxStyleChars {
			if len(lines) > 0 {
				break
			}
			// Even the first sample overflows: hard-truncate it so something
			// within budget still steers the tone.
			room := maxStyleChars - used - len([]rune("- ")) - 1
			if room <= 0 {
				break
			}
			line = "- " + digest.TruncateRunes(text, room)
			n = utf8.RuneCountInString(line) + 1
		}
		lines = append(lines, line)
		used += n
		if len(lines) >= maxStyleSamples {
			break
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n")
}

// cleanSnippet turns an FTS5 snippet (which wraps matches in << >>) into plain
// single-line text.
func cleanSnippet(s string) string {
	s = strings.NewReplacer("<<", "", ">>", "").Replace(s)
	s = strings.TrimSuffix(strings.TrimSpace(s), "...")
	s = strings.TrimPrefix(s, "...")
	return oneLine(s)
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// lastUserText returns the flattened text of the most recent genuine user
// message, skipping injected <system-reminder> messages.
func lastUserText(msgs agentcore.MessageList) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		um, ok := msgs[i].(agentcore.UserMessage)
		if !ok {
			continue
		}
		text := agentcore.ContentToText(um.Content)
		if strings.TrimSpace(text) == "" || strings.Contains(text, "<system-reminder>") {
			continue
		}
		return text
	}
	return ""
}
