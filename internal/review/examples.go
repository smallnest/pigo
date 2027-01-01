package review

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/smallnest/pigo/internal/workspace"
)

// The prompt supplies data only. Resolve a unique top-level function in the
// changed sources, then reuse the same typed probes as independent verification.
var exampleClause = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]{0,79})\(\s*(-?(?:0|[1-9][0-9]{0,14}))\s*\)\s*(?:应该|应当|应|必须|要|期望|预期|should\s+|must\s+)?(仍然|仍|还是|还|依然|still\s+)?(?:返回|等于|为|==|return|returns)\s*(-?(?:0|[1-9][0-9]{0,14}))$`)

func (c *contract) addExample(text string) bool {
	text = strings.TrimSpace(text)
	if !exampleClause.MatchString(text) {
		return false
	}
	c.add(Requirement{Text: text, Source: "example"})
	return true
}

func exampleTarget(scope string, ps *workspace.PatchSet, name string) (probeTarget, bool) {
	var found probeTarget
	for _, ch := range ps.Changes {
		rel, err := filepath.Rel(scope, filepath.FromSlash(ch.Path))
		rel = filepath.ToSlash(rel)
		if err != nil || !filepath.IsLocal(rel) || ch.AfterKind != workspace.KindFile || ch.Binary || testSource(rel) || excludedCache(rel) || strings.Contains("/"+rel, "/.") || strings.Contains("/"+rel, "/vendor/") {
			continue
		}
		if len(ch.AfterBytes) > 512<<10 {
			continue
		}
		for _, target := range probeTargets(rel, ch.AfterBytes) {
			if target.function == name {
				if found.function != "" {
					return probeTarget{}, false
				}
				found = target
			}
		}
	}
	return found, found.function != ""
}

func (r *GateOutcome) checkExamples(ctx context.Context, c contract, scope string, ps *workspace.PatchSet, base, current *workspace.Baseline) {
	remaining := 4
	for _, item := range c.items {
		if item.Source != "example" {
			continue
		}
		if r.Examples == nil {
			r.Examples = map[string]ProbeResult{}
		}
		if remaining == 0 || ctx.Err() != nil {
			return
		}
		remaining--
		match := exampleClause.FindStringSubmatch(item.Text)
		target, ok := exampleTarget(scope, ps, match[1])
		if !ok {
			continue
		}
		test, ok := target.render([]any{json.Number(match[2])}, json.Number(match[4]))
		if !ok {
			continue
		}
		result := test.result
		result.Before, result.Evidence = test.run(ctx, scope, base.ID, base)
		state, ev := test.run(ctx, scope, base.ID, current)
		result.After = state
		result.Evidence = append(result.Evidence, ev...)
		result.Verdict = "unknown"
		switch {
		case result.After == "fail":
			result.Verdict = "violated"
		case result.After == "pass" && (match[3] == "" || result.Before == "pass"):
			result.Verdict = "satisfied"
		}
		r.Examples[item.Text] = result
	}
}

func (r *GateOutcome) exampleResult(req Requirement) RequirementResult {
	result := RequirementResult{Requirement: req, Status: "unknown", Reason: "no unique supported target in changed sources or example limit reached: " + req.Text}
	if pair, ok := r.Examples[req.Text]; ok {
		result.Before, result.After, result.Status = pair.Before, pair.After, pair.Verdict
		result.Case = pair.Path
		result.Reason = fmt.Sprintf("%s → %s", result.Before, result.After)
	}
	return result
}
