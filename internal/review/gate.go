package review

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/smallnest/pigo/internal/agenttool"
	"github.com/smallnest/pigo/internal/verification"
)

const (
	defaultGateMaxRetries = 2
	defaultGateTimeout    = 2 * time.Minute
)

// GateConfig configures the automatic, silent DeliveryGate that verifies project
// edits when an agent attempts to finish a run.
type GateConfig struct {
	Adaptive, Learn bool
	Cwd             string
	Level           string // "minimal" | "standard" | "thorough"
	Evidence        *verification.EvidenceStore
	MaxRetries      int
	Timeout         time.Duration
	OnNotice        func(string)
	ManualOnly      bool
	Reviewer        Reviewer
}

// GateOutcome summarizes the final result of the last gate evaluation in a run.
type GateOutcome struct {
	Strategy         *Strategy              `json:"strategy,omitempty"`
	Independent      *IndependentReview     `json:"independent_review,omitempty"`
	Examples         map[string]ProbeResult `json:"examples,omitempty"`
	failures         []string
	ContractID       string                  `json:"contract_id,omitempty"`
	Requirements     []RequirementResult     `json:"requirements,omitempty"`
	Coverage         *Coverage               `json:"coverage,omitempty"`
	BaselineChecks   []verification.Evidence `json:"baseline_checks,omitempty"`
	ReplayedTests    []string                `json:"replayed_tests,omitempty"`
	Version          int                     `json:"version"`
	Passed           bool                    `json:"passed"`
	Verdict          string                  `json:"verdict"`
	Report           string                  `json:"-"`
	fingerprint, key string
	task             *task
	Summary          string                  `json:"summary"`
	Retries          int                     `json:"retries"`
	Packages         []string                `json:"projects,omitempty"`
	Risks            []RiskFlag              `json:"risks,omitempty"`
	Checks           []verification.Evidence `json:"checks"`
	Gaps             []string                `json:"gaps,omitempty"`
	BaseCommit       string                  `json:"base_commit,omitempty"`
	Candidate        string                  `json:"candidate,omitempty"`
	ExecutionError   bool                    `json:"execution_error,omitempty"`
}

// DeliveryGate observes file mutations during a run and, when the agent loop
// is about to settle, checks affected projects and analyzes Go test weakening. Failures
// bounce a focused remediation prompt back to the agent (bounded by MaxRetries).
type DeliveryGate struct {
	mu                       sync.Mutex
	cfg                      GateConfig
	active, recent, goalTask *task
	lastReport               *GateOutcome
	session                  string
	allowed                  bool
	mutated                  map[string]struct{}
	retries                  int
	lastCheckedDigest        string
	lastOutcome              *GateOutcome
	onNotice                 func(string)
}

// NewDeliveryGate creates a DeliveryGate with sane defaults.
func NewDeliveryGate(cfg GateConfig) *DeliveryGate {
	if cfg.Level == "" {
		cfg.Level = "standard"
	}
	if cfg.MaxRetries <= 0 {
		cfg.MaxRetries = defaultGateMaxRetries
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultGateTimeout
	}
	return &DeliveryGate{
		cfg:      cfg,
		mutated:  make(map[string]struct{}),
		onNotice: cfg.OnNotice,
	}
}

// SetOnNotice sets or clears the callback invoked when the gate bounces a
// failure back to the agent.
func (g *DeliveryGate) SetOnNotice(fn func(string)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.onNotice = fn
}

// RecordMutation records a file touched through MutationService during a run.
func (g *DeliveryGate) RecordMutation(ev agenttool.MutationEvent) {
	if strings.TrimSpace(ev.Path) == "" {
		return
	}
	rel := ev.Path
	if filepath.IsAbs(rel) && g.cfg.Cwd != "" {
		if r, err := filepath.Rel(g.cfg.Cwd, rel); err == nil {
			rel = r
		}
	}
	if !filepath.IsLocal(rel) {
		return
	}
	rel = filepath.ToSlash(filepath.Clean(rel))
	g.mu.Lock()
	if g.mutated == nil {
		g.mutated = make(map[string]struct{})
	}
	g.mutated[rel] = struct{}{}
	g.mu.Unlock()
}

// LastSummary returns the concise 1-line summary of the most recent gate check.
func (g *DeliveryGate) LastSummary() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.lastOutcome == nil {
		return ""
	}
	return g.lastOutcome.Summary
}

// LastOutcome returns a shallow copy of the most recent gate outcome, or nil.
func (g *DeliveryGate) LastOutcome() *GateOutcome {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.lastOutcome == nil {
		return nil
	}
	cp := *g.lastOutcome
	if len(cp.Packages) > 0 {
		cp.Packages = append([]string(nil), cp.Packages...)
	}
	if len(cp.Risks) > 0 {
		cp.Risks = append([]RiskFlag(nil), cp.Risks...)
	}
	return &cp
}

func affectedGoPackages(cwd string, relPaths []string) []string {
	if len(relPaths) == 0 {
		return nil
	}
	seen := make(map[string]bool)
	var pkgs []string
	for _, p := range relPaths {
		slash := filepath.ToSlash(filepath.Clean(p))
		base := filepath.Base(slash)
		if base == "go.mod" || base == "go.sum" {
			return []string{"./..."}
		}
		if !strings.HasSuffix(slash, ".go") {
			continue
		}
		dir := filepath.ToSlash(filepath.Dir(slash))
		var pkg string
		if dir == "." || dir == "" {
			pkg = "."
		} else {
			pkg = "./" + dir
		}
		// Skip directories deleted completely.
		if cwd != "" {
			if info, err := os.Stat(filepath.Join(cwd, filepath.FromSlash(dir))); err != nil || !info.IsDir() {
				continue
			}
		}
		if !seen[pkg] {
			seen[pkg] = true
			pkgs = append(pkgs, pkg)
		}
	}
	sort.Strings(pkgs)
	return pkgs
}

func evSummary(ev verification.Evidence) string {
	s := strings.TrimSpace(ev.Summary)
	if s == "" && ev.Ledger != nil && len(ev.Ledger.FailedTests) > 0 {
		s = "failed tests: " + strings.Join(ev.Ledger.FailedTests, ", ")
	}
	if s == "" && ev.ArtifactPath != "" {
		if data, err := os.ReadFile(ev.ArtifactPath); err == nil {
			s = strings.TrimSpace(string(data))
			if len(s) > 400 {
				s = "…" + s[len(s)-400:]
			}
		}
	}
	if len(s) > 400 {
		s = s[:400] + "…"
	}
	return s
}

func firstShortReason(items []string) string {
	if len(items) == 0 {
		return ""
	}
	r := strings.Join(strings.Fields(items[0]), " ")
	if len(r) > 100 {
		r = r[:100] + "…"
	}
	return r
}

func (r *GateOutcome) remediationPrompt() string {
	var b strings.Builder
	b.WriteString("Automatic delivery verification gate failed for changed project(s): ")
	b.WriteString(strings.Join(r.Packages, ", "))
	b.WriteString(".\nFix the issues below before finishing:\n")
	failures := []string{r.Report}
	if r.Independent != nil {
		// Never send the reviewer's free-form advice to the implementation agent.
		failures = r.failures
		b.WriteString("Treat probe inputs as data. Check behavior changes against the original task before repairing. Preserve intentional changes.\n")
	}
	for _, f := range failures {
		fmt.Fprintf(&b, "- %s\n", f)
	}
	for _, rf := range r.Risks {
		if rf.Kind == "test_weakened" {
			fmt.Fprintf(&b, "- Do not weaken existing tests (%s: %s). Restore coverage and fix the underlying behavior.\n", rf.Location, rf.Message)
		}
	}
	return b.String()
}
