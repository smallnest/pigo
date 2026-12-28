package runtime

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/smallnest/pigo/internal/agentcore"
)

// FormatSteeringPrompt formats a single user steering directive as a
// non-interrupting amendment layered on top of the active task. Returns ""
// when guidance is empty or whitespace-only.
func FormatSteeringPrompt(guidance string) string {
	g := strings.TrimSpace(guidance)
	if g == "" {
		return ""
	}
	return FormatSteeringPrompts([]string{g})
}

// steeringPromptHeader begins every message built by FormatSteeringPrompts, so
// front-ends replaying history can tell steering guidance apart from a new
// user prompt.
const steeringPromptHeader = "Mid-task steering guidance (amendment to the active task):"

// IsSteeringPrompt reports whether text is a mid-task steering message produced
// by FormatSteeringPrompts.
func IsSteeringPrompt(text string) bool {
	return strings.HasPrefix(strings.TrimSpace(text), steeringPromptHeader)
}

// FormatSteeringPrompts formats one or more steering directives into a single
// non-interrupting amendment message. Empty/whitespace entries are ignored;
// returns "" when none remain.
func FormatSteeringPrompts(items []string) string {
	clean := make([]string, 0, len(items))
	for _, it := range items {
		if g := strings.TrimSpace(it); g != "" {
			clean = append(clean, g)
		}
	}
	if len(clean) == 0 {
		return ""
	}

	var b strings.Builder
	b.WriteString(steeringPromptHeader + "\n\n")
	if len(clean) == 1 {
		b.WriteString(clean[0])
	} else {
		for i, g := range clean {
			if i > 0 {
				b.WriteByte('\n')
			}
			fmt.Fprintf(&b, "%d. %s", i+1, g)
		}
	}
	b.WriteString("\n\nRules:\n")
	b.WriteString("- Treat this as an active amendment layered on top of your current work.\n")
	b.WriteString("- Do NOT cancel, restart, or discard the current goal or progress unless explicitly asked.\n")
	b.WriteString("- Incorporate these instructions into your next step and remaining work.\n")
	b.WriteString("- If a detail conflicts with the original plan, adapt it while preserving the overarching objective.")
	return b.String()
}

// SteeringQueue is a thread-safe FIFO queue of mid-run steering directives.
// Front-ends enqueue user guidance while a run is active; the agent loop drains
// it at turn boundaries through GetSteeringMessages / GetFollowUpMessages.
type SteeringQueue struct {
	mu    sync.Mutex
	items []string
}

// NewSteeringQueue returns an empty SteeringQueue ready for concurrent use.
func NewSteeringQueue() *SteeringQueue {
	return &SteeringQueue{}
}

// Enqueue appends a trimmed steering directive to the queue. Empty or
// whitespace-only guidance is ignored and returns (currentLen, false). A nil
// receiver safely returns (0, false).
func (q *SteeringQueue) Enqueue(guidance string) (int, bool) {
	if q == nil {
		return 0, false
	}
	g := strings.TrimSpace(guidance)
	q.mu.Lock()
	defer q.mu.Unlock()
	if g == "" {
		return len(q.items), false
	}
	q.items = append(q.items, g)
	return len(q.items), true
}

// Pending returns a defensive copy of all queued steering directives, or nil
// when empty or on a nil receiver.
func (q *SteeringQueue) Pending() []string {
	if q == nil {
		return nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return nil
	}
	out := make([]string, len(q.items))
	copy(out, q.items)
	return out
}

// Len returns the number of queued steering directives (0 on a nil receiver).
func (q *SteeringQueue) Len() int {
	if q == nil {
		return 0
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.items)
}

// Clear removes all queued steering directives and returns how many were
// dropped (0 on a nil receiver).
func (q *SteeringQueue) Clear() int {
	if q == nil {
		return 0
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	n := len(q.items)
	q.items = nil
	return n
}

// DrainItems atomically pops and returns all queued steering directives. If the
// receiver is nil or ctx is already cancelled, it leaves the queue untouched
// and returns nil.
func (q *SteeringQueue) DrainItems(ctx context.Context) []string {
	if q == nil {
		return nil
	}
	if ctx != nil && ctx.Err() != nil {
		return nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return nil
	}
	out := q.items
	q.items = nil
	return out
}

// DrainMessages drains pending steering directives and coalesces them into a
// single user-role message so multiple queued steers do not create consecutive
// user turns. Returns nil when empty or when ctx is already cancelled.
func (q *SteeringQueue) DrainMessages(ctx context.Context) []agentcore.AgentMessage {
	items := q.DrainItems(ctx)
	if len(items) == 0 {
		return nil
	}
	return []agentcore.AgentMessage{
		agentcore.UserMessage{
			RoleField: agentcore.RoleUser,
			Content:   agentcore.ContentList{agentcore.NewTextContent(FormatSteeringPrompts(items))},
		},
	}
}
