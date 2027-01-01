package review

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/smallnest/pigo/internal/verification"
	"github.com/smallnest/pigo/internal/workspace"
)

type ChallengeReport struct {
	Version      int                                `json:"version"`
	Verdict      string                             `json:"verdict"`
	Target       string                             `json:"target"`
	Property     string                             `json:"property,omitempty"`
	Inputs       int                                `json:"inputs"`
	Inconclusive int                                `json:"inconclusive"`
	Original     []any                              `json:"original,omitempty"`
	Arguments    []any                              `json:"arguments,omitempty"`
	Results      map[string]any                     `json:"results,omitempty"`
	Expected     any                                `json:"expected,omitempty"`
	Violations   []string                           `json:"violations,omitempty"`
	Reason       string                             `json:"reason,omitempty"`
	Evidence     map[string][]verification.Evidence `json:"evidence"`
	Draft        *BehaviorContract                  `json:"draft,omitempty"`
}

func (r *ChallengeReport) Text() string {
	var out strings.Builder
	fmt.Fprintf(&out, "Challenge [%s] %s · %d inputs, %d inconclusive %s\n", r.Verdict, r.Target, r.Inputs, r.Inconclusive, r.Reason)
	if len(r.Results) > 0 {
		a, _ := json.Marshal(r.Arguments)
		b, _ := json.Marshal(r.Results)
		fmt.Fprintf(&out, "  %s → %s\n", a, b)
	}
	if r.Expected != nil {
		fmt.Fprintf(&out, "  expected %v · violations across confirmed inputs %v\n", r.Expected, r.Violations)
	}
	return out.String()
}

type challengeCandidate struct {
	id, patch string
	snap      *workspace.Baseline
}

func Distinguish(ctx context.Context, b BehaviorOptions, o ChallengeOptions) (*ChallengeReport, error) {
	if err := o.validate(); err != nil {
		return nil, err
	}
	if b.Timeout <= 0 {
		b.Timeout = defaultGateTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, b.Timeout)
	defer cancel()
	left, right, err := behaviorEndpoints(ctx, b)
	if err != nil {
		return nil, err
	}
	scope, err := moduleScope(left.RepoRoot, b.Cwd)
	if err != nil {
		return nil, err
	}
	paths, err := workspace.ChangedPaths(ctx, left, right)
	if err != nil {
		return nil, err
	}
	var seeds []BehaviorCase
	if b.Contract != nil {
		if err := b.Contract.validate(); err != nil {
			return nil, err
		}
		active, _, _ := b.Contract.activeRules()
		seeds = active.Cases
		if len(seeds) == 0 {
			return nil, fmt.Errorf("distinguish expects live function cases")
		}
	}
	sides := []challengeCandidate{{"left", "commit/" + left.BaseCommit, left}, {"right", "commit/" + right.BaseCommit, right}}
	return challenge(ctx, left, scope, paths, sides, seeds, o)
}

// Batch calls use fixed source templates and the ordinary isolated verifier.
// Null denotes an unsupported output or exception and cannot settle a dispute.
func (f challengeFunction) batch(inputs [][]any) (probe, error) {
	p, _ := f.render([]any{}, false)
	lang := sourceKind(f.path)
	file := filepath.Base(f.path)
	id := strings.TrimPrefix(p.criterion.ID, "probe/")
	var calls strings.Builder
	for _, args := range inputs {
		var params []string
		for _, arg := range args {
			value, ok := literal(arg, lang)
			if !ok {
				return probe{}, fmt.Errorf("unsupported challenge input")
			}
			params = append(params, value)
		}
		call := f.function + "(" + strings.Join(params, ",") + ")"
		switch lang {
		case "go":
			fmt.Fprintf(&calls, "func(){defer func(){if recover()!=nil{values=append(values,nil)}}();values=append(values,%s)}()\n", call)
		case "python":
			fmt.Fprintf(&calls, "        try: values.append(fn(%s))\n        except Exception: values.append(None)\n", strings.Join(params, ","))
		case "node":
			fmt.Fprintf(&calls, "try{values.push(await mod.%s)}catch{values.push(null)}\n", call)
		}
	}
	switch lang {
	case "go":
		p.source = fmt.Sprintf(`package %s
import ("testing";"encoding/json")
func TestPigo%s(t *testing.T){
values:=[]any{}
%s
b,err:=json.Marshal(values);if err!=nil{t.Fatal(err)};t.Log("PIGO_OBSERVE "+string(b))
}
`, f.pkg, id, calls.String())
	case "python":
		p.source = fmt.Sprintf(`import json,runpy,unittest
class Probe(unittest.TestCase):
    def test_%s(self):
        fn=runpy.run_path("%s")["%s"]
        values=[]
%s        print("PIGO_OBSERVE "+json.dumps(values,separators=(",",":")))
`, id, file, f.function, calls.String())
	case "node":
		p.source = fmt.Sprintf(`import test from 'node:test';
import * as mod from './%s';
test('probe_%s',async()=>{
const values=[];
%sconsole.log('PIGO_OBSERVE '+JSON.stringify(values));
});
`, file, id, calls.String())
	}
	return p, nil
}

func (f challengeFunction) trial(ctx context.Context, base *workspace.Baseline, scope string, sides []challengeCandidate, inputs [][]any) ([][]any, map[string][]verification.Evidence, error) {
	p, err := f.batch(inputs)
	if err != nil {
		return nil, nil, err
	}
	plan := verification.ValidationPlan{ID: behaviorPlanID(scope, []any{"challenge", base.ID, p.source}), Criteria: []verification.Criterion{p.criterion}}
	evs := map[string][]verification.Evidence{}
	var rows [][]any
	var reference verification.Evidence
	for i, side := range sides {
		ev, err := runChecks(ctx, side.snap, scope, base.ID, plan, side.patch, &p)
		if err != nil {
			return nil, evs, err
		}
		if len(ev) != 1 {
			return nil, evs, fmt.Errorf("missing challenge execution for %s", side.id)
		}
		e := ev[0]
		observed := observations(ev)
		// Retain digests, not arbitrary values or logs in the report.
		if e.Ledger != nil {
			e.Ledger.Observations = nil
		}
		evs[side.id] = ev
		if !e.IsEffectivePass(side.snap.ID) || e.BaseSnapshotID != base.ID || e.PatchDigest != side.patch || e.ValidationPlanID != plan.ID || e.Ledger == nil || len(e.Ledger.PassedTests) != 1 || len(observed) != 1 || i > 0 && !sameExecution(reference, e) {
			return nil, evs, fmt.Errorf("%s: incomplete or incomparable challenge execution", side.id)
		}
		reference = e
		var results []any
		for _, values := range observed {
			if len(values) != 1 || decodeBehavior(strings.NewReader(values[0]), &results, true) != nil || len(results) != len(inputs) {
				return nil, evs, fmt.Errorf("invalid challenge observations for %s", side.id)
			}
		}
		rows = append(rows, results)
	}
	return rows, evs, nil
}

func (f challengeFunction) expectation(args []any, seeds []BehaviorCase, property string) any {
	for _, s := range seeds {
		if s.Path == f.path && s.Function == f.function && slices.Equal(s.Args, args) {
			return s.Expected
		}
	}
	if len(args) != 1 {
		return nil
	}
	if property == "identity" {
		return args[0]
	}
	if x, ok := args[0].(json.Number); ok && property != "" {
		n, _ := x.Int64()
		if n < 0 {
			if property == "abs" {
				if n == -1<<63 {
					return nil
				}
				n = -n
			} else {
				n = 0
			}
		}
		return json.Number(strconv.FormatInt(n, 10))
	}
	return nil
}

func challenge(ctx context.Context, base *workspace.Baseline, scope string, paths []string, sides []challengeCandidate, seeds []BehaviorCase, o ChallengeOptions) (*ChallengeReport, error) {
	r := &ChallengeReport{Version: 1, Verdict: "unknown", Property: o.Property}
	var snaps []*workspace.Baseline
	for _, side := range sides {
		snaps = append(snaps, side.snap)
	}
	f, err := selectChallenge(ctx, scope, paths, snaps, seeds, o)
	if err != nil {
		r.Reason = err.Error()
		return r, ctx.Err()
	}
	r.Target = f.path + ":" + f.function
	inputs := f.inputs(seeds, o.MaxInputs)
	if o.Property != "" && (len(f.types) != 1 || o.Property != "identity" && (f.types[0] == "bool" || f.types[0] == "string")) {
		return nil, fmt.Errorf("property requires one compatible scalar argument")
	}
	for _, a := range inputs {
		if o.Property != "" && (f.expectation(a, nil, o.Property) == nil || f.expectation(a, seeds, o.Property) != f.expectation(a, nil, o.Property)) {
			return nil, fmt.Errorf("property conflicts with reviewed contract")
		}
	}
	rows, ev, err := f.trial(ctx, base, scope, sides, inputs)
	r.Evidence = ev
	r.Inputs = len(inputs)
	if err != nil {
		r.Reason = err.Error()
		return r, ctx.Err()
	}
	// Return a signature of the proven violations. Without an oracle only a
	// concrete difference is known, and neither output becomes an expectation.
	inspect := func(args []any, rows [][]any, k int) ([]string, bool) {
		expected := f.expectation(args, seeds, o.Property)
		var bad []string
		for i, row := range rows {
			if _, ok := literal(row[k], sourceKind(f.path)); !ok {
				return nil, false
			}
			if expected != nil && row[k] != expected {
				bad = append(bad, sides[i].id)
			}
		}
		if expected == nil {
			for _, row := range rows[1:] {
				if row[k] != rows[0][k] {
					return []string{"difference"}, true
				}
			}
		}
		return bad, true
	}
	best := -1
	var failures []string
	for k, a := range inputs {
		bad, ok := inspect(a, rows, k)
		if !ok {
			r.Inconclusive++
			continue
		}
		if len(bad) > 0 && (best < 0 || failures[0] == "difference" && bad[0] != "difference") {
			best = k
			failures = bad
		}
	}
	if best < 0 {
		if r.Inconclusive == 0 {
			r.Verdict = "no_difference"
		} else {
			r.Reason = "unsupported values or exceptions"
		}
		return r, nil
	}
	args := inputs[best]
	r.Original = args
	results := func(rows [][]any, k int) map[string]any {
		v := map[string]any{}
		for i, row := range rows {
			v[sides[i].id] = row[k]
		}
		return v
	}
	expectedOutputs := results(rows, best)
	// Shrink each dimension in batches, then confirm the witness alone in fresh trees.
	for i, v := range args {
		var trials [][]any
		scalarCandidates(v, func(x any) bool {
			a := slices.Clone(args)
			a[i] = x
			trials = append(trials, a)
			return len(trials) < o.MaxInputs
		})
		if len(trials) == 0 {
			continue
		}
		sample, _, err := f.trial(ctx, base, scope, sides, trials)
		if err != nil {
			continue
		}
		r.Inputs += len(trials)
		for k, a := range trials {
			if bad, ok := inspect(a, sample, k); ok && slices.Equal(failures, bad) {
				args = a
				expectedOutputs = results(sample, k)
				break
			}
		}
	}
	confirmed, ev, err := f.trial(ctx, base, scope, sides, [][]any{args})
	r.Inputs++
	if err != nil || !maps.EqualFunc(results(confirmed, 0), expectedOutputs, func(a, b any) bool { _, ok := literal(a, sourceKind(f.path)); return ok && a == b }) {
		r.Reason = "witness did not reproduce in isolation"
		return r, ctx.Err()
	}
	r.Arguments, r.Results, r.Evidence = args, expectedOutputs, ev
	r.Verdict = "different"
	r.Expected = f.expectation(args, seeds, o.Property)
	if r.Expected != nil {
		r.Verdict = "violated"
		r.Violations = slices.Clone(failures)
		r.Draft = &BehaviorContract{Version: 1, Cases: []BehaviorCase{{f.path, f.function, args, r.Expected}}}
		// A different candidate may fail on a different input. Never award it a
		// victory just because the first minimized witness only refutes a peer.
		for k, a := range inputs {
			bad, ok := inspect(a, rows, k)
			if !ok || !slices.ContainsFunc(bad, func(id string) bool { return id != "difference" && !slices.Contains(r.Violations, id) }) {
				continue
			}
			trial, extra, e := f.trial(ctx, base, scope, sides, [][]any{a})
			r.Inputs++
			if e != nil {
				r.Inconclusive++
				continue
			}
			again, ok := inspect(a, trial, 0)
			if !ok || !slices.Equal(bad, again) {
				r.Inconclusive++
				continue
			}
			for id, items := range extra {
				r.Evidence[id] = append(r.Evidence[id], items...)
			}
			for _, id := range bad {
				if !slices.Contains(r.Violations, id) {
					r.Violations = append(r.Violations, id)
				}
			}
			r.Draft.Cases = append(r.Draft.Cases, BehaviorCase{f.path, f.function, a, f.expectation(a, seeds, o.Property)})
		}
		if r.Inconclusive > 0 {
			r.Reason = "some property trials were inconclusive"
		}
	}
	return r, ctx.Err()
}

func (j *competitionJudge) challenge(ctx context.Context, r *CompetitionReport, snaps []*workspace.Baseline, o ChallengeOptions) error {
	var paths []string
	var sides []challengeCandidate
	for i, c := range r.Candidates {
		if c.Verdict != "satisfied" && c.Verdict != "pending" {
			continue
		}
		sides = append(sides, challengeCandidate{c.ID, c.PatchDigest, snaps[i]})
		paths = append(paths, c.Paths...)
	}
	if len(sides) == 0 || len(sides) == 1 && o.Property == "" {
		return nil
	}
	slices.Sort(paths)
	paths = slices.Compact(paths)
	result, err := challenge(ctx, j.base, j.scope, paths, sides, j.cases, o)
	if err != nil {
		return err
	}
	r.Challenge = result
	for i := range r.Candidates {
		c := &r.Candidates[i]
		if c.Verdict == "pending" {
			c.Verdict = "satisfied"
		}
		if slices.Contains(result.Violations, c.ID) {
			c.Verdict = "violated"
			c.Reason = "confirmed challenge violation"
		} else if c.Verdict == "satisfied" && (result.Verdict == "unknown" || result.Inconclusive > 0 && o.Property != "") {
			c.Verdict = "unknown"
			c.Reason = "incomplete challenge evidence"
		}
	}
	return nil
}
