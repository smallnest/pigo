package review

import (
	"context"
	"encoding/json"
	"fmt"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/smallnest/pigo/internal/verification"
	"github.com/smallnest/pigo/internal/workspace"
)

// A portable contract contains only reviewed data. No original logs, model
// messages, evidence or commands survive promotion into the new plan.
type BehaviorContract struct {
	Revision     int               `json:"revision,omitempty"`
	History      []ContractEvent   `json:"history,omitempty"`
	Version      int               `json:"version"`
	Cases        []BehaviorCase    `json:"cases,omitempty"`
	Observations []ObservationRule `json:"observations,omitempty"`
}

// ObservationRule checks the ordered observations of one exact named case.
type ObservationRule struct {
	Check    string   `json:"check"`
	Case     string   `json:"case"`
	Expected []string `json:"expected"`
}

type BehaviorCase struct {
	Path     string `json:"path"`
	Function string `json:"function"`
	Args     []any  `json:"args"`
	Expected any    `json:"expected"`
}

func decodeBehavior(in io.Reader, dst any, strict bool) error {
	dec := json.NewDecoder(in)
	dec.UseNumber()
	if strict {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if dec.Decode(new(any)) != io.EOF {
		return fmt.Errorf("unexpected data after JSON document")
	}
	return nil
}

func ReadBehaviorContract(in io.Reader) (*BehaviorContract, error) {
	var c BehaviorContract
	if err := decodeBehavior(in, &c, true); err != nil {
		return nil, err
	}
	if err := c.validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

func (c *BehaviorContract) validate() error {
	if c.Version != 1 || (len(c.Cases) > 0) == (len(c.Observations) > 0) {
		return fmt.Errorf("behavior contract requires version 1 and either cases or observations")
	}
	if len(c.Cases) > 32 || len(c.Observations) > 1024 {
		return fmt.Errorf("too many cases or observations")
	}
	names := map[caseKey]bool{}
	for _, rule := range c.Observations {
		key := caseKey{rule.Check, rule.Case}
		if names[key] || rule.Check == "" || rule.Case == "" || len(rule.Expected) == 0 || strings.IndexFunc(rule.Check+rule.Case, unicode.IsControl) >= 0 {
			return fmt.Errorf("invalid or duplicate observation for %q", rule.Case)
		}
		names[key] = true
	}
	seen := map[string]bool{}
	for i, item := range c.Cases {
		path := item.Path
		if !localPattern(path) || filepath.ToSlash(filepath.Clean(path)) != path ||
			strings.Contains("/"+path, "/.") || excludedCache(path) || len(path) > 240 || strings.IndexFunc(path, unicode.IsControl) >= 0 ||
			!token.IsIdentifier(item.Function) || len(item.Function) > 80 || item.Args == nil || len(item.Args) > 5 {
			return fmt.Errorf("invalid target or arguments in case %d", i+1)
		}
		switch filepath.Ext(path) {
		case ".go", ".py", ".js", ".cjs", ".mjs", ".ts", ".cts", ".mts":
		default:
			return fmt.Errorf("unsupported file in case %d", i+1)
		}
		if _, ok := item.template().render(item.Args, item.Expected); !ok {
			return fmt.Errorf("unsupported scalar in case %d", i+1)
		}
		key, _ := json.Marshal([]any{path, item.Function, item.Args})
		if seen[string(key)] {
			return fmt.Errorf("duplicate input in case %d", i+1)
		}
		seen[string(key)] = true
	}
	_, err := c.inventory()
	return err
}

// Used only to recompute the scenario identity. Execution always resolves a
// concrete target from the parsed source of the corresponding commit.
func (c BehaviorCase) template() probeTarget { return probeTarget{path: c.Path, function: c.Function} }

// CaptureBehavior exports named observations or independent scenarios with a
// matching comparison event on at least one side. Drafts never count as runtime
// evidence in a subsequent diff.
func CaptureBehavior(in io.Reader) (*BehaviorContract, error) {
	var r GateOutcome
	if err := decodeBehavior(in, &r, false); err != nil {
		return nil, err
	}
	if r.Version != 1 || r.Candidate == "" {
		return nil, fmt.Errorf("expected pigo verify --json with runtime evidence")
	}
	contract := &BehaviorContract{Version: 1}
	if r.Independent == nil {
		for _, ev := range r.Checks {
			if !ev.IsEffectivePass(r.Candidate) || ev.Ledger == nil || ev.ValidationPlanID == "" {
				continue
			}
			states := namedCases([]verification.Evidence{ev}, ev.ValidationPlanID, r.Candidate)
			for _, name := range ev.Ledger.PassedTests {
				obs := ev.Ledger.Observations[name]
				if len(obs) == 0 || states[caseKey{ev.CriterionID, name}] != "pass" {
					continue
				}
				contract.Observations = append(contract.Observations, ObservationRule{ev.CriterionID, strings.TrimPrefix(name, ev.CriterionID+"/"), obs})
			}
		}
		if len(contract.Observations) == 0 {
			return nil, fmt.Errorf("no passing cases with named observations to capture")
		}
		return contract, contract.validate()
	}
	for _, item := range r.Independent.Cases {
		c := BehaviorCase{item.Path, item.Function, item.Args, item.Expected}
		test, ok := c.template().render(c.Args, c.Expected)
		if !ok || len(item.Evidence) != 2 {
			continue
		}
		a, b := item.Evidence[0], item.Evidence[1]
		if a.ValidationPlanID == "" || a.ValidationPlanID != b.ValidationPlanID || a.BaseSnapshotID == "" || a.BaseSnapshotID != a.CandidateSnapshotID || a.BaseSnapshotID != b.BaseSnapshotID || b.CandidateSnapshotID != r.Candidate {
			continue
		}
		if test.state(item.Evidence[:1], a.ValidationPlanID, a.CandidateSnapshotID) == "pass" || test.state(item.Evidence[1:], b.ValidationPlanID, r.Candidate) == "pass" {
			contract.Cases = append(contract.Cases, c)
		}
	}
	if len(contract.Cases) == 0 {
		return nil, fmt.Errorf("no observed matching scenarios to capture")
	}
	return contract, contract.validate()
}

func (c BehaviorCase) label() string {
	args, _ := json.Marshal(c.Args)
	expected, _ := json.Marshal(c.Expected)
	return fmt.Sprintf("%s %s(%s) == %s", c.Path, c.Function, args[1:len(args)-1], expected)
}

func (c BehaviorCase) resolve(tree, scope string) (probe, bool, error) {
	file := filepath.Join(tree, scope, filepath.FromSlash(c.Path))
	if err := validateWorkDir(tree, filepath.Dir(file)); err != nil {
		return probe{}, false, nil
	}
	st, err := os.Lstat(file)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 512<<10 {
		return probe{}, false, nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return probe{}, false, err
	}
	for _, fn := range probeTargets(c.Path, data) {
		if fn.function == c.Function {
			test, ok := fn.render(c.Args, c.Expected)
			return test, ok, nil
		}
	}
	return probe{}, false, nil
}

func (item BehaviorCase) execute(ctx context.Context, snap *workspace.Baseline, scope, baseID, planID, patch string) ([]verification.Evidence, error) {
	var ev []verification.Evidence
	err := withVerificationTree(ctx, snap, func(tree string) error {
		test, ok, err := item.resolve(tree, scope)
		if err != nil || !ok {
			return err
		}
		plan := verification.ValidationPlan{ID: planID, Criteria: []verification.Criterion{test.criterion}}
		ev, err = runInTree(ctx, snap, tree, scope, baseID, plan, patch, &test)
		return err
	})
	return ev, err
}

func (r *BehaviorReport) replayContract(ctx context.Context, contract *BehaviorContract, scope string, base, target *workspace.Baseline) error {
	r.PlanID = behaviorPlanID(scope, contract)
	for _, item := range contract.Cases {
		template, _ := item.template().render(item.Args, item.Expected)
		delta := BehaviorDelta{RuleID: item.id(), Check: template.criterion.ID, Case: item.label(), Before: "unknown", After: "unknown"}
		for _, snap := range []*workspace.Baseline{base, target} {
			ev, err := item.execute(ctx, snap, scope, base.ID, r.PlanID, "commit/"+snap.BaseCommit)
			if err != nil {
				return err
			}
			state := template.state(ev, r.PlanID, snap.ID)
			if snap == base {
				delta.Before = state
				r.BaselineChecks = append(r.BaselineChecks, ev...)
			} else {
				delta.After = state
				r.Checks = append(r.Checks, ev...)
			}
		}
		delta.Kind = behaviorKind(delta.Before, delta.After)
		if delta.After == "fail" && delta.Before != "pass" {
			delta.Kind = "contract_violation"
		}
		if delta.Before == "unknown" || delta.After == "unknown" {
			r.Gaps = append(r.Gaps, delta.Case+": target absent, unsupported or comparison did not complete")
		}
		r.Deltas = append(r.Deltas, delta)
	}
	return nil
}

// Apply only explicitly selected observations. A missing observation or an
// uncomparable runner is a gap, never evidence of a different return value.
func (r *BehaviorReport) applyRules(rules []ObservationRule) {
	available := map[caseKey]BehaviorDelta{}
	for _, d := range r.Deltas {
		available[caseKey{d.Check, d.Case}] = d
	}
	r.Deltas = nil
	for _, rule := range rules {
		d, ok := available[caseKey{rule.Check, rule.Case}]
		if !ok {
			d = BehaviorDelta{Check: rule.Check, Case: rule.Case, Kind: "unknown"}
		}
		d.RuleID = rule.id()
		d.Expected = rule.Expected
		switch {
		case d.After == "fail":
			if d.Kind != "regression" {
				d.Kind = "contract_violation"
			}
		case d.After != "pass" || len(d.ObservationsAfter) == 0:
			d.Kind = "unknown"
		case !slices.Equal(rule.Expected, d.ObservationsAfter):
			d.Kind = "contract_violation"
		case d.Before == "pass" && len(d.ObservationsBefore) == 0:
			d.Kind = "unknown"
		case d.Kind == "changed":
			d.Kind = "accepted"
		}
		r.Deltas = append(r.Deltas, d)
	}
}
