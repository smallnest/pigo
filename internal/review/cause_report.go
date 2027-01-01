package review

import (
	"fmt"
	"io"
	"slices"
	"strings"
)

// ReadCauseReport checks internal references for offline display. It never
// executes commands, restores a patch, or imports evidence into a new run.
func ReadCauseReport(in io.Reader) (*CauseReport, error) {
	var r CauseReport
	if err := decodeBehavior(in, &r, true); err != nil {
		return nil, err
	}
	if r.Version != 1 || !slices.Contains([]string{"analyze", "minimize"}, r.Action) || r.PlanID == "" || r.BaseCommit == "" || r.TargetCommit == "" || len(r.Groups) == 0 || len(r.Groups) > 512 || len(r.Trials) > 512 || !slices.Contains([]string{"unknown", "no_failure", "not_fixed", "analyzed", "minimal"}, r.Verdict) {
		return nil, fmt.Errorf("expected a V1 cause report")
	}
	for i, g := range r.Groups {
		if g.ID != i+1 || g.Without < 0 || g.Without > len(r.Trials) || g.Alone < 0 || g.Alone > len(r.Trials) || !slices.Contains([]string{"unknown", "required", "removable", "removed"}, g.Effect) {
			return nil, fmt.Errorf("invalid group %d", i+1)
		}
	}
	for i, t := range r.Trials {
		if t.ID != i+1 || t.Snapshot == "" || t.PatchDigest == "" || !slices.Contains([]string{"satisfied", "violated", "unknown"}, t.Verdict) {
			return nil, fmt.Errorf("invalid trial %d", i+1)
		}
		prev := 0
		for _, id := range t.Included {
			if id <= prev || id > len(r.Groups) {
				return nil, fmt.Errorf("invalid selection in trial %d", t.ID)
			}
			prev = id
		}
		for _, e := range t.Checks {
			if e.BaseSnapshotID != r.Trials[0].Snapshot || e.ValidationPlanID != r.PlanID || e.CandidateSnapshotID != t.Snapshot || e.PatchDigest != t.PatchDigest {
				return nil, fmt.Errorf("mismatched evidence in trial %d", t.ID)
			}
		}
	}
	if r.Verdict == "minimal" {
		if r.Action != "minimize" || len(r.Trials) < 4 || len(r.Kept) == 0 || r.Exhausted {
			return nil, fmt.Errorf("missing reduction evidence")
		}
		if !slices.ContainsFunc(r.Trials, func(t CauseTrial) bool {
			return t.Stage == "confirm_selection" && t.Verdict == "satisfied" && t.PatchDigest == r.PatchDigest && slices.Equal(t.Included, r.Kept) && len(t.Checks) > 0
		}) {
			return nil, fmt.Errorf("invalid final confirmation")
		}
		var kept, removed []int
		for _, g := range r.Groups {
			if g.Without == 0 {
				return nil, fmt.Errorf("missing omission trial for group %d", g.ID)
			}
			trial := r.Trials[g.Without-1]
			switch g.Effect {
			case "required":
				if trial.Verdict != "violated" || len(trial.Failed) == 0 || len(kept) >= len(r.Kept) || r.Kept[len(kept)] != g.ID || !slices.Equal(trial.Included, excluding(r.Kept, len(kept), len(kept)+1)) {
					return nil, fmt.Errorf("missing necessity evidence for group %d", g.ID)
				}
				kept = append(kept, g.ID)
			case "removed":
				if trial.Verdict != "satisfied" || slices.Contains(trial.Included, g.ID) {
					return nil, fmt.Errorf("invalid removal trial for group %d", g.ID)
				}
				removed = append(removed, g.ID)
			default:
				return nil, fmt.Errorf("unproven group %d", g.ID)
			}
		}
		if !slices.Equal(r.Kept, kept) || !slices.Equal(r.Removed, removed) {
			return nil, fmt.Errorf("inconsistent final group selection")
		}
	}
	return &r, nil
}

func (r *CauseReport) Text() string {
	var out strings.Builder
	target := r.TargetCommit
	if r.Worktree {
		target += " + working tree"
	}
	fmt.Fprintf(&out, "Cause [%s] · %d/%d runs · %d groups (%q)\n%q → %q\n", r.Verdict, len(r.Trials), r.MaxRuns, len(r.Groups), r.Granularity, r.BaseCommit, target)
	if len(r.Files) > 0 {
		fmt.Fprintf(&out, "Selected files only: %q\n", r.Files)
	}
	if r.Reason != "" {
		fmt.Fprintf(&out, "Reason: %q\n", r.Reason)
	}
	for _, name := range r.Fixed {
		fmt.Fprintf(&out, "Fixed by full change: %q\n", name)
	}
	for _, g := range r.Groups {
		fmt.Fprintf(&out, "#%d %q -%d,%d +%d,%d [%s]", g.ID, g.Path, g.OldStart, g.OldLines, g.NewStart, g.NewLines, g.Effect)
		describe := func(label string, id int) {
			if id < 1 || id > len(r.Trials) {
				return
			}
			t := r.Trials[id-1]
			fmt.Fprintf(&out, " · %s T%d %s", label, id, t.Verdict)
			if len(t.Failed) > 0 {
				fmt.Fprintf(&out, " %q", t.Failed)
			}
		}
		describe("without", g.Without)
		describe("alone", g.Alone)
		out.WriteByte('\n')
	}
	if r.Verdict == "minimal" {
		fmt.Fprintf(&out, "Kept %v · removed %v · %q\nEvery single deletion from this repair failed a frozen check. Other repairs may exist.\n", r.Kept, r.Removed, r.PatchDigest)
	}
	if r.Action == "analyze" {
		fmt.Fprintln(&out, "Each omission starts from the full change. Individually removable edits may be alternatives.")
	}
	for _, t := range r.Trials {
		fmt.Fprintf(&out, "T%d %q %v → %s", t.ID, t.Stage, t.Included, t.Verdict)
		if len(t.Failed) > 0 {
			fmt.Fprintf(&out, " %q", t.Failed)
		}
		for _, gap := range t.Gaps {
			fmt.Fprintf(&out, " · %q", gap)
		}
		out.WriteByte('\n')
	}
	return out.String()
}
