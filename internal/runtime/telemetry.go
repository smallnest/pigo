// This file implements structured telemetry collection for a loop run
// (observability -- structured telemetry collection). A lightweight accumulator observes the AgentEvents the loop
// already emits and folds them into a compact summary — per-tool wall-clock
// durations, turn count, truncation count, compaction count, and the latest
// context-utilization ratio — that is surfaced once at run end as a
// TelemetryEvent (just before agent_end).
//
// The design is deliberately additive: telemetry rides the existing AgentEvent
// family and the existing stream-json output path, so no new dependency
// (Prometheus/OTLP) is introduced and existing stream-json consumers that do
// not know the "telemetry" event type keep working unchanged. Collection is
// passive — observing an event never changes loop behavior.
package runtime

import (
	"sync"
	"time"

	"github.com/smallnest/pigo/internal/agentcore"
)

// telemetry is the per-run accumulator. Most fields are folded from events on
// the single runLoop goroutine, but tool_execution_* events fire from the
// parallel tool-batch goroutines (ExecuteToolCalls), so all mutation goes
// through mu.
type telemetry struct {
	mu              sync.Mutex
	turns           int
	truncationCount int
	compactionCount int

	// toolStarts maps an in-flight tool call id to the wall-clock time its
	// execution began, so the matching end event can compute a duration. Keying
	// by call id (not tool name) keeps parallel tool batches correct.
	toolStarts map[string]time.Time
	// toolTimings aggregates finished tool durations by tool name.
	toolTimings map[string]agentcore.ToolTiming

	// cacheReadTokens / cacheWriteTokens / inputTokens / outputTokens sum Usage
	// across the run's assistant messages so the summary can report cache-hit
	// rates and token totals.
	cacheReadTokens  int
	cacheWriteTokens int
	inputTokens      int
	outputTokens     int
	// countedUsage dedupes by (API, ResponseID) so a re-delivered MessageEnd
	// for the same response (e.g. a partial and a final copy both carrying
	// Usage) cannot double count. Entries with no ResponseID are not deduped.
	countedUsage map[string]struct{}

	// contextTokens / contextWindow capture the most recent context accounting so
	// the summary can report the latest utilization ratio. contextWindow == 0
	// means the window is unknown (utilization is then reported as 0).
	contextTokens int
	contextWindow int

	// now is the clock, injectable for deterministic tests. Defaults to
	// time.Now.
	now func() time.Time
}

// newTelemetry constructs an empty accumulator using the wall clock.
func newTelemetry() *telemetry {
	return &telemetry{
		toolStarts:   make(map[string]time.Time),
		toolTimings:  make(map[string]agentcore.ToolTiming),
		countedUsage: make(map[string]struct{}),
		now:          time.Now,
	}
}

// observe folds a single emitted event into the accumulator. It is a no-op for
// event types that carry no telemetry signal, and it never mutates the event.
func (t *telemetry) observe(ev agentcore.AgentEvent) {
	if t == nil {
		return
	}
	// Streaming message events are the hottest events in a run and carry no
	// telemetry signal. Skip the mutex on that path entirely.
	switch ev.(type) {
	case agentcore.TurnStartEvent,
		agentcore.ToolExecutionStartEvent,
		agentcore.ToolExecutionEndEvent,
		agentcore.TurnEndEvent,
		agentcore.MessageEndEvent,
		agentcore.CompactionEvent:
	default:
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	switch e := ev.(type) {
	case agentcore.TurnStartEvent:
		t.turns++
	case agentcore.ToolExecutionStartEvent:
		t.toolStarts[e.ToolCallID] = t.now()
	case agentcore.ToolExecutionEndEvent:
		start, ok := t.toolStarts[e.ToolCallID]
		if !ok {
			return
		}
		delete(t.toolStarts, e.ToolCallID)
		elapsed := t.now().Sub(start).Milliseconds()
		if elapsed < 0 {
			elapsed = 0
		}
		agg := t.toolTimings[e.ToolName]
		agg.Count++
		agg.TotalMs += elapsed
		t.toolTimings[e.ToolName] = agg
	case agentcore.MessageEndEvent:
		// Early tool-loop turns emit message_end but NOT turn_end (turn_end is
		// per outer turn), so usage must be collected here to cover every LLM
		// call. TurnEnd re-offers the final message; the key dedupes it.
		if a, ok := e.Message.(agentcore.AssistantMessage); ok {
			t.countUsage(a)
		}
	case agentcore.TurnEndEvent:
		if e.Message.StopReason == agentcore.StopReasonLength {
			t.truncationCount++
		}
	case agentcore.CompactionEvent:
		// Count only successful compactions; a failed one (ErrorMessage set) left
		// the context unchanged.
		if e.ErrorMessage == "" {
			t.compactionCount++
		}
	}
}

// countUsage folds one assistant message's Usage into the run totals. The
// streaming path emits MessageEnd with the final message, then TurnEnd with
// the same message, so MessageEnd is the per-call accounting point and
// TurnEnd is ignored for tokens: counting both would double every turn.
// A message with a ResponseID is counted once per (API, ResponseID) in case
// a provider or loop re-delivers a MessageEnd for one response.
// Caller holds t.mu.
func (t *telemetry) countUsage(msg agentcore.AssistantMessage) {
	u := msg.Usage
	if u == nil {
		return
	}
	if msg.ResponseID != "" {
		key := msg.API + "\x00" + msg.ResponseID
		if _, seen := t.countedUsage[key]; seen {
			return
		}
		t.countedUsage[key] = struct{}{}
	}
	t.inputTokens += u.InputTokens
	t.outputTokens += u.OutputTokens
	t.cacheReadTokens += u.CacheReadTokens
	t.cacheWriteTokens += u.CacheWriteTokens
}

// recordContext captures the latest context-token usage and window so the
// summary can report the current utilization ratio. A non-positive window is
// treated as unknown.
func (t *telemetry) recordContext(tokens, window int) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.contextTokens = tokens
	if window > 0 {
		t.contextWindow = window
	}
}

// summary materializes the accumulated metrics into a TelemetryEvent. The
// per-tool map is copied so the emitted event does not alias the accumulator's
// live state.
func (t *telemetry) summary() agentcore.TelemetryEvent {
	t.mu.Lock()
	defer t.mu.Unlock()
	timings := make(map[string]agentcore.ToolTiming, len(t.toolTimings))
	for name, v := range t.toolTimings {
		timings[name] = v
	}
	var utilization float64
	if t.contextWindow > 0 {
		utilization = float64(t.contextTokens) / float64(t.contextWindow)
	}
	return agentcore.TelemetryEvent{
		Turns:              t.turns,
		ToolDurationsMs:    timings,
		TruncationCount:    t.truncationCount,
		CompactionCount:    t.compactionCount,
		ContextUtilization: utilization,
		ContextTokens:      t.contextTokens,
		ContextWindow:      t.contextWindow,
		CacheReadTokens:    t.cacheReadTokens,
		CacheWriteTokens:   t.cacheWriteTokens,
		InputTokens:        t.inputTokens,
		OutputTokens:       t.outputTokens,
	}
}
