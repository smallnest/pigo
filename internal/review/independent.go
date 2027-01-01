package review

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/smallnest/pigo/internal/session"
	"github.com/smallnest/pigo/internal/verification"
	"github.com/smallnest/pigo/internal/workspace"
)

// Reviewer performs one tool-free completion. It sees only the bounded JSON
// request, never the implementing agent's history or the test logs.
type Reviewer func(ctx context.Context, request string, maxTokens int) (ReviewAnswer, error)
type ReviewAnswer struct {
	Model, Text  string
	OutputTokens int
}

type IndependentReview struct {
	Model        string        `json:"model,omitempty"`
	OutputTokens int           `json:"output_tokens,omitempty"`
	Risks        []string      `json:"risks,omitempty"`
	Cases        []ProbeResult `json:"cases,omitempty"`
	Issue        string        `json:"issue,omitempty"`
}

type ProbeResult struct {
	Path     string                  `json:"path"`
	Function string                  `json:"function"`
	Args     []any                   `json:"args"`
	Expected any                     `json:"expected"`
	Before   string                  `json:"before"`
	After    string                  `json:"after"`
	Verdict  string                  `json:"verdict"`
	Evidence []verification.Evidence `json:"evidence"`
}

type reviewPlan struct {
	model  string
	tokens int
	risks  []string
	probes []probe
	issue  string
}

type reviewFile struct {
	Path    string            `json:"path"`
	Before  string            `json:"before,omitempty"`
	After   string            `json:"after"`
	Targets map[string]string `json:"targets,omitempty"`
}

type reviewRequest struct {
	Task         string        `json:"task"`
	Requirements []Requirement `json:"requirements,omitempty"`
	Tests        []string      `json:"tests,omitempty"`
	Changes      []reviewFile  `json:"changes"`
}

var sensitiveReviewText = regexp.MustCompile(`(?i)-----BEGIN [^-]*PRIVATE KEY|\bBearer\s+\S+|(?:password|passwd|secret|credential|token|api[_-]?key|authorization)[\w"']*\s*[:=]|://[^/\s]+:[^/\s]+@`)

func reviewText(s string, limit int) string {
	if sensitiveReviewText.MatchString(s) {
		return "[REDACTED]"
	}
	s = session.RedactText(s)
	return s[:min(len(s), limit)]
}

// Show the first changed region, including context, even in a large file.
func reviewChanges(scope string, ps *workspace.PatchSet) ([]reviewFile, map[string]probeTarget) {
	var files []reviewFile
	targets := map[string]probeTarget{}
	for _, ch := range ps.Changes {
		rel, err := filepath.Rel(scope, filepath.FromSlash(ch.Path))
		rel = filepath.ToSlash(rel)
		if err != nil || !filepath.IsLocal(rel) || ch.Binary || ch.AfterKind != workspace.KindFile ||
			(ch.Kind != workspace.ChangeAdd && ch.Kind != workspace.ChangeModify) ||
			isTestPath(rel) || excludedCache(rel) || len(rel) > 240 ||
			strings.Contains("/"+rel, "/.") || strings.Contains("/"+rel, "/vendor/") {
			continue
		}
		switch filepath.Ext(rel) {
		case ".go", ".py", ".js", ".mjs", ".cjs", ".ts", ".mts", ".cts", ".rs", ".kt", ".java":
		default:
			continue
		}
		lower := strings.ToLower(rel)
		if strings.Contains(lower, "secret") || strings.Contains(lower, "credential") || strings.Contains(lower, "password") || reviewText(rel, 240) != rel || strings.IndexFunc(rel, unicode.IsControl) >= 0 {
			continue
		}
		a, b := ch.BeforeBytes, ch.AfterBytes
		if len(a)+len(b) > 512<<10 || !utf8.Valid(a) || !utf8.Valid(b) {
			continue
		}
		i := 0
		for i < len(a) && i < len(b) && a[i] == b[i] {
			i++
		}
		start := max(0, i-512)
		f := reviewFile{Path: rel, Before: reviewText(string(a[start:]), 1200), After: reviewText(string(b[start:]), 2800), Targets: map[string]string{}}
		if f.After == "[REDACTED]" || sensitiveReviewText.Match(a) || sensitiveReviewText.Match(b) {
			continue
		}
		for _, target := range probeTargets(rel, b) {
			if len(targets) >= 40 {
				break
			}
			id := fmt.Sprintf("t%d", len(targets)+1)
			f.Targets[id] = target.function
			targets[id] = target
		}
		files = append(files, f)
		if len(files) == 6 {
			break
		}
	}
	return files, targets
}

type reviewBudget struct {
	remaining int
	charge    func(int)
}

// Reserve the end of the overall budget for fingerprinting and the regular
// report. An optional review timeout must not erase a known suite failure.
func (t *task) independent(ctx context.Context, reviewer Reviewer, auto bool, scope string, ps *workspace.PatchSet, c contract, items []verification.Evidence, current *workspace.Baseline) *IndependentReview {
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-min(remaining/5, 2*time.Second)))
		defer cancel()
	}
	var plan *reviewPlan
	var budget reviewBudget
	if auto {
		plan, budget = t.review, t.budget
	}
	if plan == nil {
		plan = budget.propose(ctx, reviewer, t.title, scope, ps, c, items)
		if auto {
			t.review = plan
		}
	}
	return plan.execute(ctx, scope, t.base, current)
}

func (budget reviewBudget) propose(ctx context.Context, reviewer Reviewer, title, scope string, ps *workspace.PatchSet, c contract, items []verification.Evidence) *reviewPlan {
	req := reviewRequest{Task: reviewText(title, 1500)}
	changes, targets := reviewChanges(scope, ps)
	if len(changes) == 0 {
		return &reviewPlan{issue: "no eligible changed source"}
	}
	req.Changes = changes
	for _, r := range c.items[:min(len(c.items), 16)] {
		r.Text = reviewText(r.Text, 240)
		r.Test = reviewText(r.Test, 128)
		r.Check = reviewText(r.Check, 128)
		req.Requirements = append(req.Requirements, r)
	}
	for _, ev := range items {
		if ev.Ledger == nil || ev.Executor == "race" {
			continue
		}
		for _, name := range ev.Ledger.ExecutedTests {
			if len(req.Tests) >= 40 {
				break
			}
			req.Tests = append(req.Tests, reviewText(name, 120))
		}
	}
	payload, _ := json.Marshal(req)
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	limit := 1024
	if budget.remaining > 0 {
		limit = min(limit, budget.remaining)
	}
	if ctx.Err() != nil {
		return &reviewPlan{issue: "review timed out or cancelled"}
	}
	answer, err := reviewer(ctx, string(payload), limit)
	p := &reviewPlan{model: answer.Model, tokens: answer.OutputTokens}
	if budget.charge != nil && p.tokens > 0 {
		budget.charge(p.tokens)
	}
	switch {
	case ctx.Err() != nil:
		p.issue = "review timed out or cancelled"
	case err != nil:
		p.issue = "review unavailable (check connection and credentials)"
	case !p.parse(answer.Text, targets):
		p.issue = "invalid review proposal"
	case len(p.probes) == 0:
		p.issue = "no executable scenarios proposed"
	}
	return p
}

// Validate the whole proposal before creating any test files. The model can
// reference an opaque target ID, never a path, identifier, or command.
func (p *reviewPlan) parse(raw string, targets map[string]probeTarget) bool {
	if len(raw) > 12<<10 || !utf8.ValidString(raw) {
		return false
	}
	var answer struct {
		Risks []string `json:"risks"`
		Cases []struct {
			Target   string `json:"target"`
			Args     []any  `json:"args"`
			Expected any    `json:"expected"`
		} `json:"cases"`
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	if dec.Decode(&answer) != nil || dec.Decode(new(any)) != io.EOF || answer.Cases == nil || len(answer.Cases) > 3 || len(answer.Risks) > 3 {
		return false
	}
	for i, s := range answer.Risks {
		if len(s) > 480 || strings.IndexFunc(s, unicode.IsControl) >= 0 {
			return false
		}
		answer.Risks[i] = reviewText(s, 480)
	}
	var probes []probe
	for _, c := range answer.Cases {
		target, ok := targets[c.Target]
		if !ok || c.Args == nil || len(c.Args) > 5 {
			return false
		}
		test, ok := target.render(c.Args, c.Expected)
		if !ok || slices.ContainsFunc(probes, func(old probe) bool { return old.name == test.name }) {
			return false
		}
		probes = append(probes, test)
	}
	p.risks, p.probes = answer.Risks, probes
	return true
}

func (p *reviewPlan) execute(ctx context.Context, scope string, base, current *workspace.Baseline) *IndependentReview {
	result := &IndependentReview{Model: p.model, OutputTokens: p.tokens, Risks: p.risks, Issue: p.issue}
	for _, test := range p.probes {
		r := test.result
		var before, after []verification.Evidence
		r.Before, before = test.run(ctx, scope, base.ID, base)
		r.After, after = test.run(ctx, scope, base.ID, current)
		r.Evidence = append(before, after...)
		r.Verdict = "unknown"
		switch {
		case r.After == "pass":
			r.Verdict = "satisfied"
		case r.Before == "pass" && r.After == "fail" && base.ID != current.ID:
			r.Verdict = "violated"
		}
		result.Cases = append(result.Cases, r)
	}
	return result
}

func (r *IndependentReview) describe() (lines, gaps, failures []string) {
	lines = append(lines, fmt.Sprintf("Independent review %s · probes: %d", r.Model, len(r.Cases)))
	if r.Issue != "" {
		gaps = append(gaps, "independent review: "+r.Issue)
	}
	for _, risk := range r.Risks {
		lines = append(lines, "Advisory: "+risk)
	}
	for _, c := range r.Cases {
		args, _ := json.Marshal(c.Args)
		expected, _ := json.Marshal(c.Expected)
		desc := fmt.Sprintf("Probe %s %s(%s) == %s: %s → %s [%s]", c.Path, c.Function, args[1:len(args)-1], expected, c.Before, c.After, c.Verdict)
		lines = append(lines, desc)
		switch c.Verdict {
		case "violated":
			failures = append(failures, desc)
		case "unknown":
			gaps = append(gaps, desc)
		}
	}
	return
}
