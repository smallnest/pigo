package review

import (
	"context"
	"fmt"
	"reflect"
	"slices"

	"github.com/smallnest/pigo/internal/workspace"
)

type causeSearch struct {
	progress *autoProgress
	judge    *competitionJudge
	report   *CauseReport
	set      *workspace.InterventionSet
	cache    map[string]int
	reserve  int
}

func (s *causeSearch) run(ctx context.Context, ids []int, stage string, fresh bool) (CauseTrial, error) {
	r, j := s.report, s.judge
	key := fmt.Sprint(ids)
	if !fresh {
		if id := s.cache[key]; id > 0 {
			return r.Trials[id-1], nil
		}
		if len(r.Trials) >= r.MaxRuns-s.reserve {
			r.Exhausted = true
			return CauseTrial{Verdict: "unknown"}, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return CauseTrial{}, err
	}
	snap, err := s.set.Subset(j.base, ids)
	if err != nil {
		return CauseTrial{}, err
	}
	c := Competitor{Verdict: "unknown", Snapshot: snap.ID}
	if snap == j.base {
		c.PatchDigest = "commit/" + j.base.BaseCommit
		observed, err := j.observe(ctx, snap, c.PatchDigest)
		if err != nil {
			return CauseTrial{}, err
		}
		if stage == "baseline" {
			j.before = observed
		}
		c.Checks = observed.checks
		j.assess(&c, observed)
	} else {
		if err := j.evaluate(ctx, &c, snap, nil); err != nil {
			return CauseTrial{}, err
		}
	}
	t := trialResult(len(r.Trials)+1, stage, ids, c)
	r.Trials = append(r.Trials, t)
	if !fresh {
		s.cache[key] = t.ID
	}
	if stage == "confirm_selection" || s.progress != nil && stage == "confirm_full" && r.Trials[0].Verdict == "satisfied" {
		r.Patch = c.Patch
	}
	return t, nil
}

func sameTrial(a, b CauseTrial) bool {
	if a.Verdict != b.Verdict || a.Snapshot != b.Snapshot || a.PatchDigest != b.PatchDigest || !slices.Equal(a.Failed, b.Failed) || len(a.Checks) != len(b.Checks) {
		return false
	}
	for i, x := range a.Checks {
		y := b.Checks[i]
		if !sameExecution(x, y) || x.CriterionID != y.CriterionID || x.Status != y.Status || x.ExitCode != y.ExitCode || !reflect.DeepEqual(x.Ledger, y.Ledger) {
			return false
		}
	}
	return true
}

func (s *causeSearch) execute(ctx context.Context, all []int, minimize bool) error {
	r := s.report
	before, err := s.run(ctx, []int{}, "baseline", false)
	if err != nil {
		return err
	}
	full, err := s.run(ctx, all, "full", false)
	if err != nil {
		return err
	}
	switch {
	case before.Verdict == "satisfied" && s.progress != nil:
		if full.Verdict != "satisfied" {
			r.Reason = "candidate failed or incomplete with passing base"
			if full.Verdict == "violated" {
				r.Verdict = "not_fixed"
			}
			return nil
		}
		for _, trial := range []CauseTrial{before, full} {
			replay, e := s.run(ctx, trial.Included, "confirm_"+trial.Stage, true)
			if e != nil {
				return e
			}
			if !sameTrial(trial, replay) {
				r.Patch = nil
				r.Reason = "unstable control"
				return nil
			}
		}
		r.Verdict = "no_failure"
		r.PatchDigest = full.PatchDigest
		r.Reason = "both versions pass; no demonstrated repair"
		return nil
	case before.Verdict == "satisfied":
		r.Verdict = "no_failure"
		r.Reason = "base already passes, no observed failure to explain"
		return nil
	case before.Verdict != "violated":
		r.Reason = "base has no complete, comparable failing assertion"
		return nil
	case full.Verdict == "violated":
		r.Verdict = "not_fixed"
		r.Reason = "full change still violates frozen checks"
		return nil
	case full.Verdict != "satisfied":
		r.Reason = "full change lacks comparable passing evidence"
		return nil
	}
	r.Fixed = slices.Clone(before.Failed)
	// Always keep fresh controls for the base and full implementation. A
	// reduced subset also needs its own confirmation before it may be exported.
	s.reserve = 2
	kept := all
	if minimize {
		s.reserve++
		kept, err = s.reduce(ctx, all)
	} else {
		err = s.analyze(ctx, all)
	}
	if err != nil {
		return err
	}
	for _, control := range []CauseTrial{before, full} {
		stage := "confirm_" + control.Stage
		if control.ID == full.ID && minimize && slices.Equal(kept, all) {
			continue // confirm this snapshot last
		}
		again, e := s.run(ctx, control.Included, stage, true)
		if e != nil {
			return e
		}
		if !sameTrial(control, again) {
			r.Reason = "control changed on replay: " + control.Stage
			r.Patch = nil
			return nil
		}
	}
	// Confirm retained groups in the final context, so a one-off failing
	// deletion cannot certify minimality. The empty subset was confirmed above.
	if minimize && !r.Exhausted && len(kept) > 1 {
		const reserve = 1
		for _, id := range kept {
			g := &r.Groups[id-1]
			if g.Effect != "required" {
				continue
			}
			if len(r.Trials) >= r.MaxRuns-reserve {
				r.Exhausted = true
				break
			}
			drop := r.Trials[g.Without-1]
			again, e := s.run(ctx, drop.Included, "confirm_without", true)
			if e != nil {
				return e
			}
			if !sameTrial(drop, again) {
				g.Effect = "unknown"
				r.Reason = "single deletion was unstable on replay"
				return nil
			}
		}
	}
	if minimize {
		original := r.Trials[s.cache[fmt.Sprint(kept)]-1]
		again, e := s.run(ctx, kept, "confirm_selection", true)
		if e != nil {
			return e
		}
		if !sameTrial(original, again) {
			r.Reason = "reduced repair did not reproduce"
			r.Patch = nil
			return nil
		}
	}
	if r.Exhausted || slices.ContainsFunc(r.Groups, func(g CauseGroup) bool { return g.Effect == "unknown" }) {
		r.Reason = "unresolved counterfactuals, no minimality claim"
		if r.Exhausted {
			r.Reason = "trial budget exhausted before confirming all effects"
		}
		r.Patch = nil
		return nil
	}
	if !minimize {
		r.Verdict = "analyzed"
		return nil
	}
	r.Kept = kept
	for _, g := range r.Groups {
		if g.Effect == "removed" {
			r.Removed = append(r.Removed, g.ID)
		}
	}
	r.Verdict = "minimal"
	r.PatchDigest = r.Trials[len(r.Trials)-1].PatchDigest
	return nil
}

func excluding(ids []int, start, end int) []int {
	return append(slices.Clone(ids[:start]), ids[end:]...)
}

// Leave-one-out and singleton trials answer different questions. Two
// alternative repairs can each be sufficient and individually removable.
func (s *causeSearch) analyze(ctx context.Context, all []int) error {
	for i := range all {
		t, err := s.run(ctx, excluding(all, i, i+1), "without", false)
		if err != nil {
			return err
		}
		g := &s.report.Groups[i]
		g.Without = t.ID
		switch t.Verdict {
		case "satisfied":
			g.Effect = "removable"
		case "violated":
			g.Effect = "required"
		}
	}
	for i, id := range all {
		t, err := s.run(ctx, []int{id}, "alone", false)
		if err != nil {
			return err
		}
		s.report.Groups[i].Alone = t.ID
		if t.Verdict == "unknown" {
			s.report.Groups[i].Effect = "unknown"
		}
	}
	return nil
}

// Test complements of progressively smaller chunks, restarting after every
// successful removal. At the fixed point every remaining single deletion has
// been tried against this exact selection, not an earlier superset.
func (s *causeSearch) reduce(ctx context.Context, all []int) ([]int, error) {
	kept := slices.Clone(all)
	if s.progress != nil && len(s.progress.Kept) > 0 {
		hint := s.progress.Kept
		if !slices.IsSorted(hint) || !slices.Equal(slices.Compact(slices.Clone(hint)), hint) || hint[0] < 1 || hint[len(hint)-1] > len(all) {
			return nil, fmt.Errorf("invalid checkpoint selection")
		}
		t, err := s.run(ctx, hint, "resume_subset", false)
		if err != nil {
			return nil, err
		}
		if t.Verdict == "satisfied" {
			kept = slices.Clone(hint)
			for _, id := range all {
				if !slices.Contains(kept, id) {
					g := &s.report.Groups[id-1]
					g.Effect = "removed"
					g.Without = t.ID
				}
			}
		}
	}
	for width := (len(kept) + 1) / 2; width > 0; {
		reduced := false
		for start := 0; start < len(kept); start += width {
			end := min(start+width, len(kept))
			subset := excluding(kept, start, end)
			t, err := s.run(ctx, subset, "remove", false)
			if err != nil {
				return nil, err
			}
			if s.report.Exhausted {
				return kept, nil
			}
			if t.Verdict != "satisfied" {
				continue
			}
			for _, id := range kept[start:end] {
				g := &s.report.Groups[id-1]
				g.Effect = "removed"
				g.Without = t.ID
			}
			kept = subset
			if s.progress != nil {
				s.progress.Kept = kept
				if err := s.progress.save(); err != nil {
					return nil, err
				}
			}
			reduced = true
			break
		}
		if reduced {
			width = min(width, (len(kept)+1)/2)
		} else {
			width /= 2
		}
	}
	for i, id := range kept {
		t, err := s.run(ctx, excluding(kept, i, i+1), "without", false)
		if err != nil {
			return nil, err
		}
		g := &s.report.Groups[id-1]
		g.Without = t.ID
		if t.Verdict == "violated" {
			g.Effect = "required"
		}
	}
	return kept, nil
}
