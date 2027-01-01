package runtime

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/smallnest/pigo/internal/agentcore"
)

// PlanSnapshot is an immutable view of the session's Plan Mode state.
type PlanSnapshot struct {
	Active    bool
	Task      string
	LastPlan  string
	StartedAt time.Time
}

// PlanState tracks whether the session is currently in read-only Plan Mode and
// retains the latest planned task and draft so /plan proceed and /plan goal can
// execute it cleanly. Safe for concurrent access.
type PlanState struct {
	mu        sync.RWMutex
	active    bool
	task      string
	lastPlan  string
	startedAt time.Time
}

// NewPlanState returns an inactive PlanState.
func NewPlanState() *PlanState { return &PlanState{} }

// Enter activates Plan Mode. When task is non-empty (after trimming) it updates
// the active task, resets LastPlan, and stamps StartedAt.
func (s *PlanState) Enter(task string) {
	if s == nil {
		return
	}
	trimmed := strings.TrimSpace(task)
	s.mu.Lock()
	defer s.mu.Unlock()
	wasActive := s.active
	s.active = true
	if trimmed != "" {
		s.task = trimmed
		s.lastPlan = ""
		s.startedAt = time.Now()
	} else if !wasActive {
		s.startedAt = time.Now()
	}
}

// Exit deactivates Plan Mode while retaining Task and LastPlan so a subsequent
// /plan proceed or /plan goal can reference them.
func (s *PlanState) Exit() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active = false
}

// Active reports whether Plan Mode is currently enabled. Safe on nil receiver.
func (s *PlanState) Active() bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.active
}

// RecordPlan captures the latest non-empty plan draft while Plan Mode is active.
func (s *PlanState) RecordPlan(text string) {
	if s == nil {
		return
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.active {
		return
	}
	s.lastPlan = trimmed
}

// Snapshot returns an immutable copy of the current Plan Mode state.
func (s *PlanState) Snapshot() PlanSnapshot {
	if s == nil {
		return PlanSnapshot{}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return PlanSnapshot{
		Active:    s.active,
		Task:      s.task,
		LastPlan:  s.lastPlan,
		StartedAt: s.startedAt,
	}
}

// Clear resets all fields individually under lock so the mutex is preserved.
func (s *PlanState) Clear() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active = false
	s.task = ""
	s.lastPlan = ""
	s.startedAt = time.Time{}
}

// PlanBlockedTools lists tools that modify files, run commands, mutate
// schedules, or dispatch sub-agents/swarms. All of them are hidden from LLM
// tool advertisements and blocked at execution time while Plan Mode is active.
var PlanBlockedTools = map[string]bool{
	"write":           true,
	"edit":            true,
	"bash":            true,
	"kill_bash":       true,
	"task":            true,
	"swarm":           true,
	"swarm_board":     true,
	"schedule_create": true,
	"schedule_delete": true,
}

// FilterPlanTools returns a copy of tools excluding PlanBlockedTools, keeping
// original order. Returns a non-nil empty slice when every tool is filtered.
func FilterPlanTools(tools []agentcore.AgentTool) []agentcore.AgentTool {
	out := make([]agentcore.AgentTool, 0, len(tools))
	for _, t := range tools {
		if t == nil || PlanBlockedTools[t.Name()] {
			continue
		}
		out = append(out, t)
	}
	return out
}

// PlanBeforeToolCall enforces Plan Mode's read-only boundary at execution time
// as defense-in-depth behind FilterPlanTools.
func PlanBeforeToolCall(state *PlanState) agentcore.BeforeToolCallFunc {
	return func(ctx context.Context, call agentcore.AgentToolCall) *agentcore.BeforeToolCallDecision {
		if state == nil || !state.Active() || !PlanBlockedTools[call.Name] {
			return nil
		}
		msg := fmt.Sprintf(
			"tool %q is disabled in plan mode (read-only). Finish drafting the plan first, then run /plan proceed, /plan goal, or /plan off to make edits.",
			call.Name,
		)
		return &agentcore.BeforeToolCallDecision{
			Block:   true,
			Content: &agentcore.ContentList{agentcore.NewTextContent(msg)},
		}
	}
}

// PlanReminderProvider injects ephemeral read-only planning guidance on each
// turn while Plan Mode is active.
type PlanReminderProvider struct {
	State *PlanState
}

// Name implements ReminderProvider.
func (p *PlanReminderProvider) Name() string { return "plan" }

// Reminder implements ReminderProvider.
func (p *PlanReminderProvider) Reminder(ctx context.Context, _ agentcore.MessageList) (string, bool) {
	if p == nil || p.State == nil {
		return "", false
	}
	snap := p.State.Snapshot()
	if !snap.Active {
		return "", false
	}
	var b strings.Builder
	b.WriteString("You are in PLAN MODE (read-only).\n")
	if snap.Task != "" {
		fmt.Fprintf(&b, "\nActive planning task: %s\n", snap.Task)
	}
	b.WriteString("\nRules:\n")
	b.WriteString("- Explore the codebase using read-only tools only; do NOT modify files, run shell commands, or dispatch mutating work.\n")
	b.WriteString("- If requirements are ambiguous or multiple approaches exist, ask concise clarifying questions with recommended options.\n")
	b.WriteString("- Produce or refine a structured, reviewable Implementation Plan with sections: Scope, Affected Files & Symbols, Ordered Steps, Risks & Edge Cases, and Verification Plan.\n")
	b.WriteString("- Stop after presenting the plan and wait for user approval (/plan proceed, /plan goal, or /plan off).")
	return b.String(), true
}

// FormatPlanPrompt wraps a task description with Antigravity-style planning
// instructions for /plan <task>.
func FormatPlanPrompt(task string) string {
	t := strings.TrimSpace(task)
	if t == "" {
		return ""
	}
	return "Plan the following task in read-only mode before making any edits:\n\n" +
		t +
		"\n\nFollow this workflow:\n" +
		"1. Explore the codebase read-only to understand affected files, callers, conventions, and tests.\n" +
		"2. If anything is ambiguous or involves important trade-offs, ask targeted clarifying questions with a recommended option for each.\n" +
		"3. Draft a structured, reviewable Implementation Plan with:\n" +
		"   - Scope\n" +
		"   - Affected Files & Symbols\n" +
		"   - Ordered Steps\n" +
		"   - Risks & Edge Cases\n" +
		"   - Verification Plan\n" +
		"4. Do NOT modify files or claim implementation is done; wait for approval (/plan proceed, /plan goal, or /plan off)."
}

// FormatPlanProceedPrompt instructs the agent to execute the approved plan.
func FormatPlanProceedPrompt(notes string) string {
	base := "The implementation plan above is approved. Execute it step-by-step now, keeping changes minimal and scoped, and verify each milestone with the real tests/checks."
	if n := strings.TrimSpace(notes); n != "" {
		return base + "\n\nAdditional guidance:\n" + n
	}
	return base
}

// FormatPlanGoalObjective builds an autonomous /goal objective from an
// approved implementation plan.
func FormatPlanGoalObjective(snap PlanSnapshot, notes string) string {
	var b strings.Builder
	b.WriteString("Execute the approved implementation plan from the conversation above end-to-end and verify every deliverable with real test/build evidence before calling goal_complete.")
	if task := strings.TrimSpace(snap.Task); task != "" {
		fmt.Fprintf(&b, "\n\nOriginal task: %s", task)
	}
	if n := strings.TrimSpace(notes); n != "" {
		fmt.Fprintf(&b, "\n\nAdditional guidance: %s", n)
	}
	return b.String()
}

// FormatPlanStatus renders a concise multi-line status report for /plan status.
func FormatPlanStatus(snap PlanSnapshot) string {
	var b strings.Builder
	if snap.Active {
		b.WriteString("plan mode: on (read-only)")
	} else {
		b.WriteString("plan mode: off")
	}
	if snap.Task != "" {
		fmt.Fprintf(&b, "\ntask:      %s", snap.Task)
	}
	if snap.Active && !snap.StartedAt.IsZero() {
		fmt.Fprintf(&b, "\nelapsed:   %s", time.Since(snap.StartedAt).Round(time.Second))
	}
	if snap.LastPlan != "" {
		b.WriteString("\ndraft:     captured (ready for /plan proceed or /plan goal)")
	} else {
		b.WriteString("\ndraft:     none yet")
	}
	b.WriteString("\ncommands:  /plan <task> | on | off | status | proceed [notes] | goal [--tokens N] [notes]")
	return b.String()
}

// VerificationTask includes the original task and the reviewed draft only
// when executing an approved plan. Never carry its checks into unrelated turns.
func (s *PlanState) VerificationTask(prompt string) string {
	if !strings.HasPrefix(prompt, FormatPlanProceedPrompt("")) && !strings.HasPrefix(prompt, FormatPlanGoalObjective(PlanSnapshot{}, "")) {
		return prompt
	}
	snap := s.Snapshot()
	return strings.TrimSpace(snap.Task + "\n" + prompt + "\n" + snap.LastPlan)
}
