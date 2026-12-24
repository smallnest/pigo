package review

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/smallnest/pigo/internal/agentcore"
	"github.com/smallnest/pigo/internal/agenttool"
	"github.com/smallnest/pigo/internal/verification"
	"github.com/smallnest/pigo/internal/workspace"
)

const (
	defaultGateMaxRetries = 2
	defaultGateTimeout    = 2 * time.Minute
)

// GateConfig configures the automatic, silent DeliveryGate that verifies Go
// edits when an agent attempts to finish a run.
type GateConfig struct {
	Cwd        string
	Level      string // "minimal" | "standard" | "thorough"
	Evidence   *verification.EvidenceStore
	MaxRetries int
	Timeout    time.Duration
	OnNotice   func(string)
}

// GateOutcome summarizes the final result of the last gate evaluation in a run.
type GateOutcome struct {
	Passed   bool
	Summary  string
	Retries  int
	Packages []string
	Risks    []RiskFlag
}

// DeliveryGate observes file mutations during a run and, when the agent loop
// is about to settle, runs go build / go test -json -count=1 (+ -race on
// thorough) and AST test-weakening checks on changed Go packages. Hard failures
// bounce a focused remediation prompt back to the agent (bounded by MaxRetries).
type DeliveryGate struct {
	mu                sync.Mutex
	cfg               GateConfig
	base              *workspace.Baseline
	mutated           map[string]struct{}
	retries           int
	lastCheckedDigest string
	lastOutcome       *GateOutcome
	onNotice          func(string)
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

// BeginRun resets per-run gate state and captures a fresh git baseline when
// available (non-fatal outside a git repository).
func (g *DeliveryGate) BeginRun(ctx context.Context) {
	var base *workspace.Baseline
	if hasGoMod(g.cfg.Cwd) {
		if b, err := workspace.CaptureBaseline(ctx, g.cfg.Cwd, workspace.BaselineOptions{}); err == nil {
			base = b
		}
	}
	g.mu.Lock()
	g.base = base
	g.mutated = make(map[string]struct{})
	g.retries = 0
	g.lastCheckedDigest = ""
	g.lastOutcome = nil
	g.mu.Unlock()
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

// FollowUpMessages implements the runtime GetFollowUpMessages seam. It returns
// nil immediately when no Go files changed, when the context is cancelled, or
// when all checks pass (or retries are exhausted).
func (g *DeliveryGate) FollowUpMessages(ctx context.Context, _ *agentcore.AgentContext) []agentcore.AgentMessage {
	if ctx.Err() != nil || !hasGoMod(g.cfg.Cwd) {
		return nil
	}

	g.mu.Lock()
	base := g.base
	mutatedCopy := make([]string, 0, len(g.mutated))
	for p := range g.mutated {
		mutatedCopy = append(mutatedCopy, p)
	}
	prevDigest := g.lastCheckedDigest
	level := strings.ToLower(strings.TrimSpace(g.cfg.Level))
	maxRetries := g.cfg.MaxRetries
	timeout := g.cfg.Timeout
	evStore := g.cfg.Evidence
	cwd := g.cfg.Cwd
	g.mu.Unlock()

	candSnapID := fmt.Sprintf("gate-%d", time.Now().UnixNano())
	var ps *workspace.PatchSet
	pathSet := make(map[string]struct{}, len(mutatedCopy))
	for _, p := range mutatedCopy {
		pathSet[p] = struct{}{}
	}
	if base != nil {
		if diffPS, err := workspace.DiffAgainstBaseline(ctx, base, cwd, candSnapID); err == nil {
			ps = diffPS
			for _, ch := range ps.Changes {
				pathSet[filepath.ToSlash(filepath.Clean(ch.Path))] = struct{}{}
			}
		}
	}

	allPaths := make([]string, 0, len(pathSet))
	for p := range pathSet {
		allPaths = append(allPaths, p)
	}
	sort.Strings(allPaths)

	pkgs := affectedGoPackages(cwd, allPaths)
	if len(pkgs) == 0 {
		return nil
	}

	digest := computeGateDigest(cwd, ps, allPaths)
	if digest != "" && digest == prevDigest {
		return nil
	}

	baseSnapID := "base-direct"
	if base != nil {
		baseSnapID = base.ID
	}
	patchDig := ""
	if ps != nil {
		patchDig = ps.Digest()
	}

	vctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var allEv []verification.Evidence
	runCrit := func(id, title, verifierName string, v verification.Verifier) ([]verification.Evidence, error) {
		evs, err := v.Run(vctx, verification.VerifyRequest{
			BaseSnapshotID:      baseSnapID,
			CandidateSnapshotID: candSnapID,
			PatchDigest:         patchDig,
			ValidationPlanID:    "delivery-gate",
			WorkingDir:          cwd,
			Criterion: verification.Criterion{
				ID:       id,
				Title:    title,
				Verifier: verifierName,
				Args:     pkgs,
				Required: true,
			},
		})
		if err != nil {
			return nil, err
		}
		allEv = append(allEv, evs...)
		if evStore != nil {
			evStore.RecordAll(evs...)
		}
		return evs, nil
	}

	buildPassed := true
	testsPassed := false
	racePassed := false
	var hardFailures []string
	var softNotes []string

	pkgLabel := strings.Join(pkgs, " ")
	buildEvs, buildErr := runCrit("build", "go build "+pkgLabel, "build", verification.BuildVerifier{})
	if buildErr != nil {
		buildPassed = false
		hardFailures = append(hardFailures, fmt.Sprintf("go build error: %v", buildErr))
	} else {
		for _, ev := range buildEvs {
			if isHardFailure(ev.Status) {
				buildPassed = false
				hardFailures = append(hardFailures, fmt.Sprintf("go build %s: %s", ev.Status, evSummary(ev)))
			}
		}
	}

	if buildPassed && level != "minimal" {
		testsPassed = true
		testEvs, testErr := runCrit("go_test", "go test -json -count=1 "+pkgLabel, "go_test", verification.GoTestVerifier{})
		if testErr != nil {
			testsPassed = false
			hardFailures = append(hardFailures, fmt.Sprintf("go test error: %v", testErr))
		} else {
			for _, ev := range testEvs {
				switch {
				case isHardFailure(ev.Status):
					testsPassed = false
					hardFailures = append(hardFailures, fmt.Sprintf("go test %s: %s", ev.Status, evSummary(ev)))
				case ev.Status == verification.StatusInconclusive:
					softNotes = append(softNotes, "no tests in pkg")
				}
			}
		}
	}

	if buildPassed && testsPassed && level == "thorough" {
		racePassed = true
		raceEvs, raceErr := runCrit("race", "go test -race -json -count=1 "+pkgLabel, "race", verification.GoTestVerifier{Race: true})
		if raceErr != nil {
			racePassed = false
			hardFailures = append(hardFailures, fmt.Sprintf("go test -race error: %v", raceErr))
		} else {
			for _, ev := range raceEvs {
				if isHardFailure(ev.Status) {
					racePassed = false
					hardFailures = append(hardFailures, fmt.Sprintf("go test -race %s: %s", ev.Status, evSummary(ev)))
				}
			}
		}
	}

	risks := AnalyzeRisks(ps, racePassed)
	var riskKinds []string
	seenRisk := map[string]bool{}
	for _, rf := range risks {
		if rf.Kind == "test_weakened" {
			hardFailures = append(hardFailures, fmt.Sprintf("test_weakened (%s): %s", rf.Location, rf.Message))
		} else if rf.Severity == "high" || rf.Severity == "medium" {
			if !seenRisk[rf.Kind] {
				seenRisk[rf.Kind] = true
				riskKinds = append(riskKinds, rf.Kind)
			}
		}
	}

	if ctx.Err() != nil {
		return nil
	}

	g.mu.Lock()
	g.lastCheckedDigest = digest
	if len(hardFailures) > 0 && g.retries < maxRetries {
		g.retries++
		attempt := g.retries
		cb := g.onNotice
		g.mu.Unlock()
		reason := firstShortReason(hardFailures)
		if cb != nil {
			cb(fmt.Sprintf("delivery gate: %s — asking agent to fix (%d/%d)…", reason, attempt, maxRetries))
		}
		prompt := formatGateRemediationPrompt(pkgs, hardFailures, risks)
		return []agentcore.AgentMessage{
			agentcore.UserMessage{
				RoleField: agentcore.RoleUser,
				Content:   agentcore.ContentList{agentcore.NewTextContent(prompt)},
			},
		}
	}

	retries := g.retries
	passed := len(hardFailures) == 0
	var summary string
	if passed {
		checks := "go build"
		if level != "minimal" {
			checks = "go build & go test"
		}
		if level == "thorough" && racePassed {
			checks = "go build & go test & -race"
		}
		summary = fmt.Sprintf("✓ Verified: %s PASS (%d pkg)", checks, len(pkgs))
		if len(softNotes) > 0 {
			summary += " · " + strings.Join(uniqueStrings(softNotes), ", ")
		}
		if len(riskKinds) > 0 {
			summary += " · risks: " + strings.Join(riskKinds, ", ")
		}
	} else {
		summary = fmt.Sprintf("⚠ Delivery gate unresolved after %d retries: %s", retries, firstShortReason(hardFailures))
	}
	g.lastOutcome = &GateOutcome{
		Passed:   passed,
		Summary:  summary,
		Retries:  retries,
		Packages: pkgs,
		Risks:    risks,
	}
	g.mu.Unlock()
	return nil
}

func hasGoMod(cwd string) bool {
	if cwd == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(cwd, "go.mod"))
	return err == nil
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

func computeGateDigest(cwd string, ps *workspace.PatchSet, paths []string) string {
	if ps != nil {
		return ps.Digest()
	}
	h := sha256.New()
	for _, p := range paths {
		h.Write([]byte(p))
		h.Write([]byte{0})
		if data, err := os.ReadFile(filepath.Join(cwd, filepath.FromSlash(p))); err == nil {
			h.Write(data)
		} else {
			h.Write([]byte("<deleted>"))
		}
		h.Write([]byte{0})
	}
	return "gate-" + hex.EncodeToString(h.Sum(nil))[:16]
}

func isHardFailure(s verification.Status) bool {
	return s == verification.StatusFailed || s == verification.StatusInfrastructureError || s == verification.StatusCancelled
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

func formatGateRemediationPrompt(pkgs []string, failures []string, risks []RiskFlag) string {
	var b strings.Builder
	b.WriteString("Automatic delivery verification gate failed for changed Go package(s): ")
	b.WriteString(strings.Join(pkgs, ", "))
	b.WriteString(".\nFix the issues below before finishing:\n")
	for _, f := range failures {
		fmt.Fprintf(&b, "- %s\n", f)
	}
	for _, rf := range risks {
		if rf.Kind == "test_weakened" {
			fmt.Fprintf(&b, "- Do not weaken existing tests (%s: %s). Restore coverage and fix the underlying behavior.\n", rf.Location, rf.Message)
		}
	}
	return b.String()
}

func uniqueStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
