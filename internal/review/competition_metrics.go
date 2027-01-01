package review

import (
	"context"
	"fmt"
	"go/parser"
	"go/token"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/smallnest/pigo/internal/verification"
	"github.com/smallnest/pigo/internal/workspace"
)

// Selection is opt-in. All dimensions are minimized, never traded against
// failing checks. Unknown measurements cannot disqualify a rival as a loser.
type Selection struct {
	Prefer            string `json:"prefer,omitempty"`
	Pareto            bool   `json:"pareto,omitempty"`
	MaxMemory         int64  `json:"max_memory_bytes,omitempty"`
	NoNewDependencies bool   `json:"no_new_dependencies,omitempty"`
	Samples           int    `json:"samples,omitempty"`
}

type Measurements struct {
	ChangedFiles   int                       `json:"changed_files"`
	ChangedLines   int                       `json:"changed_lines"`
	Imports        []string                  `json:"new_imports,omitempty"`
	ImportsUnknown bool                      `json:"imports_unknown,omitempty"`
	Security       []string                  `json:"security_signals,omitempty"`
	APIChanges     []string                  `json:"api_changes,omitempty"`
	Risks          []RiskFlag                `json:"risks,omitempty"`
	Durations      []int64                   `json:"suite_samples_us,omitempty"`
	P99            int64                     `json:"suite_p99_us,omitempty"`
	PeakRSS        int64                     `json:"peak_rss_bytes,omitempty"`
	Trials         [][]verification.Evidence `json:"trials,omitempty"`
}

func (s *Selection) validate() error {
	if !slices.Contains([]string{"", "memory", "latency", "maintenance", "security", "compatibility", "dependencies"}, s.Prefer) || s.MaxMemory < 0 || s.Samples < 0 || s.Samples == 1 || s.Samples > 100 {
		return fmt.Errorf("invalid preference, memory limit or sample count (2–100)")
	}
	if s.Samples == 0 && (s.Pareto || s.MaxMemory > 0 || s.Prefer == "latency" || s.Prefer == "memory") {
		s.Samples = 3
	}
	return nil
}

var (
	importLine    = regexp.MustCompile(`(?m)(?:^\s*from\s+|^\s*import\s+|\bfrom\s*|\brequire\s*\(\s*|\bimport\s*\(\s*)["']?([@.\w/-]+)`)
	dangerousCall = regexp.MustCompile(`\b(?:eval|exec|system|os\.system|subprocess\.run|exec\.Command|unsafe\.Pointer|child_process\.exec|yaml\.load|pickle\.loads)\s*\(`)
	publicAPI     = regexp.MustCompile(`(?m)^(?:def [a-zA-Z]\w*\([^)]*\)|class [A-Za-z]\w*|export (?:async )?(?:function|class|const) \w+(?:\([^)]*\))?|(?:module\.)?exports\.\w+)`)
)

func imports(path string, src []byte) (map[string]bool, bool) {
	names := map[string]bool{}
	switch sourceKind(path) {
	case "go":
		if len(src) == 0 {
			return names, true
		}
		f, e := parser.ParseFile(token.NewFileSet(), path, src, parser.ImportsOnly)
		if e != nil {
			return nil, false
		}
		for _, imp := range f.Imports {
			name, e := strconv.Unquote(imp.Path.Value)
			if e != nil {
				return nil, false
			}
			names[name] = true
		}
	case "python", "node", "jvm":
		for _, m := range importLine.FindAllSubmatch(src, -1) {
			names[string(m[1])] = true
		}
	default:
		return names, false
	}
	return names, true
}

func measureChanges(c *Competitor, changes []workspace.FileChange) *Measurements {
	m := &Measurements{ChangedFiles: len(changes)}
	race := slices.ContainsFunc(c.Checks, func(e verification.Evidence) bool { return e.Executor == "race" && e.IsEffectivePass(c.Snapshot) })
	m.Risks = AnalyzeRisks(&workspace.PatchSet{Changes: changes}, race)
	for _, risk := range m.Risks {
		if risk.Kind == "exported_api_changed" {
			m.APIChanges = append(m.APIChanges, risk.Location+": "+risk.Message)
		}
	}
	for line := range strings.SplitSeq(string(c.Patch), "\n") {
		if (strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-")) && !strings.HasPrefix(line, "+++ ") && !strings.HasPrefix(line, "--- ") {
			m.ChangedLines++
		}
	}
	added := map[string]bool{}
	for _, ch := range changes {
		a, b := string(ch.BeforeBytes), string(ch.AfterBytes)
		before, ok1 := imports(ch.Path, ch.BeforeBytes)
		after, ok2 := imports(ch.Path, ch.AfterBytes)
		m.ImportsUnknown = m.ImportsUnknown || !ok1 || !ok2
		for name := range after {
			if !before[name] {
				added[name] = true
			}
		}
		if sourceKind(ch.Path) != "go" {
			for _, api := range publicAPI.FindAllString(a, -1) {
				if !strings.Contains(b, api) {
					m.APIChanges = append(m.APIChanges, ch.Path+": "+api)
				}
			}
		}
		if sensitiveReviewText.MatchString(b) && !sensitiveReviewText.MatchString(a) {
			m.Security = append(m.Security, ch.Path+": possible embedded secret")
		}
		old := map[string]int{}
		for _, op := range dangerousCall.FindAllString(a, -1) {
			old[op]++
		}
		for _, op := range dangerousCall.FindAllString(b, -1) {
			if old[op] <= 0 {
				m.Security = append(m.Security, ch.Path+": "+op)
			}
			old[op]--
		}
	}
	m.Imports = slices.Sorted(maps.Keys(added))
	return m
}

func (j *competitionJudge) profile(ctx context.Context, c *Competitor, snap *workspace.Baseline, s Selection) {
	m := c.Metrics
	if s.NoNewDependencies && len(m.Imports) > 0 {
		c.Verdict = "rejected"
		c.Reason = "new imports prohibited"
		return
	}
	if m.ImportsUnknown && (s.Pareto || s.NoNewDependencies || s.Prefer == "dependencies") {
		c.Verdict = "unknown"
		c.Reason = "cannot compare imports"
		return
	}
	if s.Samples == 0 {
		return
	}
	if len(c.Checks) == 0 {
		c.Verdict = "unknown"
		c.Reason = "measurement requires project checks or function cases"
		return
	}
	// Re-run all checks serially after the concurrent correctness phase. Report
	// end-to-end check process times, never infer application/request latency.
	memoryAvailable := true
	for range s.Samples {
		run, err := j.observe(ctx, snap, c.PatchDigest)
		if err != nil {
			c.Verdict = "unknown"
			c.Reason = "measurement unavailable"
			return
		}
		trial := Competitor{Snapshot: c.Snapshot, PatchDigest: c.PatchDigest, Verdict: "unknown"}
		j.assess(&trial, run)
		m.Trials = append(m.Trials, run.checks)
		if trial.Verdict != "satisfied" {
			c.Verdict = "unknown"
			c.Reason = "inconsistent results on repeated verification"
			return
		}
		var us int64
		for _, e := range run.checks {
			us += e.FinishedAt.Sub(e.StartedAt).Microseconds()
			if e.PeakRSSBytes <= 0 {
				memoryAvailable = false
			}
			m.PeakRSS = max(m.PeakRSS, e.PeakRSSBytes)
		}
		m.Durations = append(m.Durations, us)
	}
	sorted := slices.Clone(m.Durations)
	slices.Sort(sorted)
	m.P99 = sorted[(99*len(sorted)+99)/100-1]
	if !memoryAvailable {
		m.PeakRSS = 0
		if s.Pareto || s.Prefer == "memory" || s.MaxMemory > 0 {
			c.Verdict = "unknown"
			c.Reason = "peak RSS unavailable"
			return
		}
	}
	if s.MaxMemory > 0 && m.PeakRSS > s.MaxMemory {
		c.Verdict = "rejected"
		c.Reason = "measured peak RSS exceeds memory policy"
	}
}

func (m *Measurements) dimensions() map[string]int64 {
	return map[string]int64{"latency": m.P99, "memory": m.PeakRSS, "maintenance": int64(m.ChangedLines), "files": int64(m.ChangedFiles), "dependencies": int64(len(m.Imports)), "security": int64(len(m.Security)), "compatibility": int64(len(m.APIChanges))}
}

func dominates(a, b *Measurements) bool {
	strict := false
	other := b.dimensions()
	for k, v := range a.dimensions() {
		if v > other[k] {
			return false
		}
		if v < other[k] {
			strict = true
		}
	}
	return strict
}

func (r *CompetitionReport) rank(s Selection) {
	var finalists []Competitor
	for _, a := range r.Candidates {
		if a.Verdict != "satisfied" {
			continue
		}
		if s.Pareto && slices.ContainsFunc(r.Candidates, func(b Competitor) bool { return b.Verdict == "satisfied" && dominates(b.Metrics, a.Metrics) }) {
			continue
		}
		if s.Pareto {
			r.Frontier = append(r.Frontier, a.ID)
		}
		finalists = append(finalists, a)
	}
	if r.Verdict != "tie" || r.Challenge != nil && r.Challenge.Verdict != "no_difference" && r.Challenge.Verdict != "violated" {
		return
	}
	if slices.ContainsFunc(r.Candidates, func(c Competitor) bool { return c.Verdict == "unknown" }) {
		return
	}
	if s.Prefer != "" && len(finalists) > 0 {
		best := finalists[0].Metrics.dimensions()[s.Prefer]
		for _, c := range finalists {
			best = min(best, c.Metrics.dimensions()[s.Prefer])
		}
		finalists = slices.DeleteFunc(finalists, func(c Competitor) bool { return c.Metrics.dimensions()[s.Prefer] > best })
	}
	if len(finalists) == 1 && slices.ContainsFunc(r.Candidates, func(c Competitor) bool {
		return c.ID != finalists[0].ID && c.Verdict == "satisfied" && c.PatchDigest != "" && c.PatchDigest == finalists[0].PatchDigest
	}) {
		r.Reason = "identical implementations cannot be separated by measurement noise"
		return
	}
	if len(finalists) == 1 {
		r.Winner = finalists[0].ID
		r.Verdict = "winner"
		r.Reason = "unique finalist under explicit selection policy"
	}
}
