package semantic

import (
	"strings"
	"sync"
	"time"
)

// diagKey identifies a diagnostic independently of its line number so inserting
// leading lines in a file never turns an existing error into a "new" error.
type diagKey struct {
	file     string
	severity string
	code     string
	message  string
	lineText string
}

func makeDiagKey(d Diagnostic) diagKey {
	return diagKey{
		file:     d.File,
		severity: d.Severity,
		code:     d.Code,
		message:  strings.TrimSpace(d.Message),
		lineText: strings.TrimSpace(d.LineText),
	}
}

// DiffDiagnostics returns diagnostics present in cur that were not present in
// base, using multiset subtraction keyed by (file, severity, code, message,
// normalized line text) to tolerate line-number drift.
func DiffDiagnostics(base, cur []Diagnostic) []Diagnostic {
	counts := make(map[diagKey]int, len(base))
	for _, d := range base {
		counts[makeDiagKey(d)]++
	}
	var delta []Diagnostic
	for _, d := range cur {
		k := makeDiagKey(d)
		if counts[k] > 0 {
			counts[k]--
			continue
		}
		delta = append(delta, d)
	}
	return delta
}

// DiagnosticTracker gates asynchronous diagnostics by monotonic version numbers
// (defending against out-of-order LSP notifications when publishDiagnostics.version
// is omitted) and groups multi-file edits into batches.
type DiagnosticTracker struct {
	mu       sync.Mutex
	base     []Diagnostic
	prev     []Diagnostic
	cur      []Diagnostic
	version  int64
	batchID  int64
	inBatch  bool
	scope    map[string]bool
	state    DiagnosticState
	hasBase  bool
	lastTime time.Time
}

// NewDiagnosticTracker constructs an empty tracker in DiagnosticUnknown state.
func NewDiagnosticTracker() *DiagnosticTracker {
	return &DiagnosticTracker{
		state: DiagnosticUnknown,
		scope: map[string]bool{},
	}
}

// BeginEditBatch opens a multi-file edit batch; intermediate edits mark prior
// diagnostics stale without spamming the model with transient refactor errors.
func (t *DiagnosticTracker) BeginEditBatch() int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.batchID++
	t.inBatch = true
	t.scope = map[string]bool{}
	t.state = DiagnosticStale
	return t.batchID
}

// RecordEdit increments the logical document version and marks diagnostics stale.
func (t *DiagnosticTracker) RecordEdit(file string) int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.version++
	t.scope[file] = true
	t.state = DiagnosticStale
	return t.version
}

// ApplyDiagnostics commits diagnostics for version. Stale (older-version)
// notifications are dropped silently so out-of-order LSP replies never clobber
// newer state.
func (t *DiagnosticTracker) ApplyDiagnostics(version int64, state DiagnosticState, diags []Diagnostic) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if version < t.version {
		return false
	}
	if !t.hasBase {
		t.base = append([]Diagnostic(nil), diags...)
		t.hasBase = true
	}
	t.version = version
	t.cur = append([]Diagnostic(nil), diags...)
	t.state = state
	t.lastTime = time.Now().UTC()
	return true
}

// EndEditBatch closes the current batch and produces a DiagnosticReport carrying
// both base-relative and previous-batch-relative deltas.
func (t *DiagnosticTracker) EndEditBatch(state DiagnosticState, diags []Diagnostic, note string) DiagnosticReport {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.inBatch = false
	if state == DiagnosticComplete {
		if !t.hasBase {
			t.base = append([]Diagnostic(nil), diags...)
			t.hasBase = true
		}
		t.cur = append([]Diagnostic(nil), diags...)
	}
	t.state = state
	t.lastTime = time.Now().UTC()

	rep := DiagnosticReport{
		BatchID:   t.batchID,
		Version:   t.version,
		State:     state,
		Note:      note,
		CheckedAt: t.lastTime,
	}
	for f := range t.scope {
		rep.Scope = append(rep.Scope, f)
	}
	if state == DiagnosticComplete {
		rep.DeltaFromBase = DiffDiagnostics(t.base, t.cur)
		rep.DeltaFromPrev = DiffDiagnostics(t.prev, t.cur)
		t.prev = append([]Diagnostic(nil), t.cur...)
	}
	return rep
}

// CurrentVersion returns the latest tracked edit version.
func (t *DiagnosticTracker) CurrentVersion() int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.version
}

// CurrentState returns the current DiagnosticState.
func (t *DiagnosticTracker) CurrentState() DiagnosticState {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.state
}
