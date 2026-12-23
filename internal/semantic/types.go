// Package semantic implements lightweight, task-aware semantic context
// optimization for Go repositories (docs/design-semantic-sandbox-review.md §3).
// It separates L0 (go/parser outline) from L1 (go/types references), tracks
// unresolved/incomplete blast-radius uncertainty, tolerates line-number drift in
// delta diagnostics, and batches multi-file edits before diagnosing.
package semantic

import "time"

// DiagnosticState explicitly distinguishes complete diagnostics from pending,
// unknown, or stale states so incomplete analysis is never treated as "0 errors".
type DiagnosticState string

const (
	DiagnosticComplete DiagnosticState = "complete"
	DiagnosticPending  DiagnosticState = "pending"
	DiagnosticUnknown  DiagnosticState = "unknown"
	DiagnosticStale    DiagnosticState = "stale"
)

// Diagnostic represents one compiler or language-server diagnostic.
type Diagnostic struct {
	File     string `json:"file"`
	Line     int    `json:"line"`
	Col      int    `json:"col"`
	Severity string `json:"severity"` // "error" | "warning" | "info"
	Code     string `json:"code,omitempty"`
	Message  string `json:"message"`
	LineText string `json:"line_text,omitempty"`
	Source   string `json:"source,omitempty"`
}

// DiagnosticReport carries delta diagnostics along with version and state.
type DiagnosticReport struct {
	BatchID       int64           `json:"batch_id"`
	Version       int64           `json:"version"`
	State         DiagnosticState `json:"state"`
	DeltaFromBase []Diagnostic    `json:"delta_from_base,omitempty"`
	DeltaFromPrev []Diagnostic    `json:"delta_from_prev,omitempty"`
	Scope         []string        `json:"scope,omitempty"`
	Note          string          `json:"note,omitempty"`
	CheckedAt     time.Time       `json:"checked_at"`
}

// Confidence expresses how trustworthy a BlastReport is.
type Confidence string

const (
	ConfidenceLow    Confidence = "low"
	ConfidenceMedium Confidence = "medium"
	ConfidenceHigh   Confidence = "high"
)

// SymbolRef uniquely identifies a Go declaration inside the repository.
type SymbolRef struct {
	File string `json:"file"`
	Path string `json:"path"` // e.g. "type:Loop", "func:Run", "func:(*Loop).Run"
	Kind string `json:"kind"` // "type" | "func" | "method" | "var" | "const"
}

// Reference records a static reference that could not be fully resolved
// (e.g. interface dynamic dispatch, function value, reflection, build tag).
type Reference struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Symbol string `json:"symbol"`
	Reason string `json:"reason"`
}

// TestRef points to a test function prioritized by blast radius.
type TestRef struct {
	File     string `json:"file"`
	Package  string `json:"package"`
	Function string `json:"function"`
	Reason   string `json:"reason"`
}

// BuildContext documents the GOOS/GOARCH/build constraints under which analysis ran.
type BuildContext struct {
	GOOS   string   `json:"goos"`
	GOARCH string   `json:"goarch"`
	Tags   []string `json:"tags,omitempty"`
}

// BlastReport ALWAYS carries uncertainty metadata. It prioritizes which tests
// to run first and MUST NEVER be used alone to skip tests permanently.
type BlastReport struct {
	ChangedSymbols []SymbolRef  `json:"changed_symbols"`
	AffectedTests  []TestRef    `json:"affected_tests,omitempty"`
	Callers        []SymbolRef  `json:"callers,omitempty"`
	Confidence     Confidence   `json:"confidence"`
	Unresolved     []Reference  `json:"unresolved,omitempty"`
	Incomplete     bool         `json:"incomplete"`
	BuildContext   BuildContext `json:"build_context"`
	Note           string       `json:"note,omitempty"`
}

// TaskContextResult mirrors the v2 §3.1 task-aware context output.
type TaskContextResult struct {
	Symbol              SymbolRef `json:"symbol"`
	Implementation      string    `json:"implementation"`
	BehavioralNotes     []string  `json:"behavioral_notes,omitempty"`
	RelatedTests        []string  `json:"related_tests,omitempty"`
	UnverifiedAssume    []string  `json:"unverified_assumptions,omitempty"`
	EstimatedTokenCost  int       `json:"estimated_token_cost"`
	SemanticLevel       string    `json:"semantic_level"` // "L0" | "L1"
}
