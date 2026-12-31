package tui

import (
	"time"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/dream"
)

// This file defines the tea.Msg types the event bridge (bridge.go) produces from
// a run's AgentEvents (US-004, SPEC 5.1). Each raw runtime signal is converted to
// exactly one of these value types so the Bubble Tea Update loop can dispatch on
// them with a plain type switch, keeping all run-time state changes on the tea
// goroutine (node #388 wires them into Model.Update). Every type is a value (not
// a pointer) so it flows through the tea.Msg (any) channel without aliasing the
// producer goroutine's state.

// textDeltaMsg carries the newest suffix of streaming assistant text — the bytes
// produced since the previous delta for the current turn (see DrainStream's
// OnText contract).
type textDeltaMsg struct{ delta string }

// turnEndMsg fires once per completed turn with the final assistant message and
// the tool results produced during it.
type turnEndMsg struct {
	msg             agentcore.AssistantMessage
	results         []agentcore.ToolResultMessage
	thoughtDuration time.Duration
}

// turnStartMsg begins one collapsible assistant activity group.
type turnStartMsg struct{}

// flushScrollbackMsg triggers a deferred flush of committed transcript blocks
// after exiting an AltScreen modal back to inline mode.
type flushScrollbackMsg struct{}

// gateNoticeMsg surfaces an automatic delivery verification gate bounce-back
// notice in the TUI transcript.
type gateNoticeMsg struct{ text string }

// toolStartMsg is emitted before a tool runs. input holds the decoded call
// arguments when they are a JSON object; it is nil otherwise (the raw Args are
// an untyped any at the event layer).
type toolStartMsg struct {
	id    string
	name  string
	input map[string]any
	// batchID, batchSize and index identify the call's batch (one assistant
	// message's tool calls), how many calls it holds and this call's position in
	// it. A parallel batch starts its calls from concurrent goroutines, so the
	// messages arrive in an arbitrary order; index lets the transcript restore
	// the source order, and batchSize tells it when every call has arrived so the
	// batch's rows are settled (see transcript.addToolCard, cardRuns).
	batchID   int
	batchSize int
	index     int
}

// toolUpdateMsg carries a partial result streamed during a tool's execution.
type toolUpdateMsg struct {
	id      string
	partial string
}

// toolEndMsg is emitted when a tool finishes. ok is false when the tool reported
// an error; result is the tool's textual output; details carries the tool's
// result metadata (Details) when it reported any, e.g. edit's diff.
type toolEndMsg struct {
	id      string
	ok      bool
	result  string
	details any
}

// subagentProgressMsg carries a running sub-agent's structured progress
// (translated from agentcore.SubAgentProgressEvent). id is the parent task
// tool-call id (the row key, matching the task's toolStartMsg/toolEndMsg id);
// desc is the task description (may be empty); activity is the current phase
// ("Reading"/"Editing"/…, never empty); tokens is a coarse output estimate
// (0 = unknown). Elapsed is NOT carried — the model computes it from the row's
// start time so the panel stays live without an event per frame.
type subagentProgressMsg struct {
	id       string
	desc     string
	model    string
	activity string
	tokens   int
	done     bool
}

// telemetryMsg carries the run's end-of-run telemetry summary.
type telemetryMsg struct{ ev agentcore.TelemetryEvent }

// compactionStartMsg signals that the loop is about to compact the context
// window. It pins the spinner to a "Compacting conversation…" label while the
// summarization request is in flight; compactionMsg clears it.
type compactionStartMsg struct{}

// compactionMsg signals that the loop compacted the context window. The event's
// details are not needed by the transcript, so it is a bare signal.
type compactionMsg struct{}

// runEndMsg is the final message: the run has fully drained. err is non-nil when
// the run ended in error (or was interrupted).
type runEndMsg struct{ err error }

// shellEscapeMsg carries the captured result of a "!cmd" shell escape run off
// the Bubble Tea goroutine (see Model.runShellEscapeCmd). command is the text
// after the leading "!"; output is the combined stdout/stderr; exit is the
// command's exit status (-1 when it never started); err is non-nil only when the
// command could not be launched or was cancelled.
type shellEscapeMsg struct {
	command string
	output  string
	exit    int
	err     error
}

// statusSequenceMsg carries an already-encoded OSC 7501 sequence emitted from a
// run-goroutine callback (for example the remote permission confirm seam). The
// model writes it through tea.Raw on the Bubble Tea goroutine.
type statusSequenceMsg struct{ sequence string }

// remoteInputMsg carries a prompt submitted from the paired remote browser
// (remote-control, #443). The listener Cmd (Model.waitRemoteInput) blocks on the
// bridge's RemoteInput channel and emits one per submission, re-issued after each
// so successive remote prompts keep arriving.
type remoteInputMsg struct{ text string }

// steerAppliedMsg signals that queued mid-run steering directives were drained
// into the active agent loop.
type steerAppliedMsg struct{ count int }

// dreamDoneMsg reports completion of either a background startup or a manual
// /dream consolidation subprocess.
type dreamDoneMsg struct {
	background bool
	report     dream.Report
	err        error
}
