package review

import (
	"fmt"
	"time"

	"github.com/smallnest/pigo/internal/verification"
	"github.com/smallnest/pigo/internal/workspace"
)

// CriterionResult reconciles one ValidationPlan criterion against recorded
// evidence bound strictly to the current CandidateSnapshotID.
type CriterionResult struct {
	CriterionID string                  `json:"criterion_id"`
	Title       string                  `json:"title"`
	Required    bool                    `json:"required"`
	Status      verification.Status     `json:"status"`
	Provenance  verification.Provenance `json:"provenance,omitempty"`
	Summary     string                  `json:"summary"`
	EvidenceID  string                  `json:"evidence_id,omitempty"`
	Fresh       bool                    `json:"fresh"` // true iff bound to Bundle.CandidateSnapshotID
}

// BranchSummary records one hypothesis/branch in a /speculate race report.
type BranchSummary struct {
	ID         string              `json:"id"`
	Hypothesis string              `json:"hypothesis"`
	Candidate  string              `json:"candidate_snapshot_id,omitempty"`
	Status     verification.Status `json:"status"`
	Eliminated string              `json:"eliminated,omitempty"`
	ProbeNote  string              `json:"probe_note,omitempty"`
}

// RaceReport summarizes a hypothesis-driven speculative run.
type RaceReport struct {
	WinnerID      string          `json:"winner_id,omitempty"`
	Branches      []BranchSummary `json:"branches"`
	SharedFacts   []string        `json:"shared_facts,omitempty"`
	BudgetSummary string          `json:"budget_summary,omitempty"`
}

// Bundle is the human decision artifact rendered by /review. It never claims
// pass for stale, missing, model-claimed, or mismatched-version evidence.
type Bundle struct {
	ID                  string                  `json:"id"`
	TaskTitle           string                  `json:"task_title"`
	BaseSnapshotID      string                  `json:"base_snapshot_id"`
	CandidateSnapshotID string                  `json:"candidate_snapshot_id"`
	PatchDigest         string                  `json:"patch_digest"`
	CreatedAt           time.Time               `json:"created_at"`
	Criteria            []CriterionResult       `json:"criteria"`
	Evidences           []verification.Evidence `json:"evidences"`
	RiskFlags           []RiskFlag              `json:"risk_flags,omitempty"`
	Speculation         *RaceReport             `json:"speculation,omitempty"`
	RemainingRisks      []string                `json:"remaining_risks,omitempty"`
	EvidenceConsistent  bool                    `json:"evidence_consistent"`
	ReadyToApply        bool                    `json:"ready_to_apply"`
}

// BuildInput collects everything Bundle needs without letting review execute
// commands or touch the workspace.
type BuildInput struct {
	ID                  string
	TaskTitle           string
	BaseSnapshotID      string
	CandidateSnapshotID string
	Patch               *workspace.PatchSet
	Plan                *verification.ValidationPlan
	Evidence            *verification.EvidenceStore
	Speculation         *RaceReport
}

// BuildBundle constructs a Bundle enforcing invariants I2, I3, and I4.
func BuildBundle(in BuildInput) *Bundle {
	b := &Bundle{
		ID:                  in.ID,
		TaskTitle:           in.TaskTitle,
		BaseSnapshotID:      in.BaseSnapshotID,
		CandidateSnapshotID: in.CandidateSnapshotID,
		CreatedAt:           time.Now().UTC(),
		Speculation:         in.Speculation,
		EvidenceConsistent:  true,
		ReadyToApply:        true,
	}
	if in.Patch != nil {
		b.PatchDigest = in.Patch.Digest()
	}

	var allEv []verification.Evidence
	if in.Evidence != nil {
		allEv = in.Evidence.All()
	}
	b.Evidences = allEv

	racePassed := false
	for _, ev := range allEv {
		if ev.Executor == "race" && ev.IsEffectivePass(in.CandidateSnapshotID) {
			racePassed = true
			break
		}
	}

	b.RiskFlags = AnalyzeRisks(in.Patch, racePassed)

	if in.Plan != nil {
		for _, c := range in.Plan.Criteria {
			cr := reconcileCriterion(c, allEv, in.CandidateSnapshotID)
			b.Criteria = append(b.Criteria, cr)
			if c.Required && !(cr.Fresh && cr.Provenance == verification.ProvenanceRuntimeObserved && cr.Status == verification.StatusPassed) {
				b.ReadyToApply = false
			}
			if !cr.Fresh && cr.EvidenceID != "" {
				b.EvidenceConsistent = false
				b.RemainingRisks = append(b.RemainingRisks, fmt.Sprintf("evidence for %q is stale or targets a different snapshot", c.Title))
			}
			if cr.Status == verification.StatusInconclusive || cr.Status == verification.StatusSkipped || cr.Status == verification.StatusCancelled {
				b.RemainingRisks = append(b.RemainingRisks, fmt.Sprintf("%q is %s (%s)", c.Title, cr.Status, cr.Summary))
			}
		}
	} else if len(allEv) > 0 {
		anyFreshPass := false
		for _, ev := range allEv {
			if ev.Status == verification.StatusStale || (in.CandidateSnapshotID != "" && ev.CandidateSnapshotID != in.CandidateSnapshotID) {
				b.EvidenceConsistent = false
				continue
			}
			if ev.IsEffectivePass(in.CandidateSnapshotID) {
				anyFreshPass = true
			}
			if ev.Status == verification.StatusFailed || ev.Status == verification.StatusInfrastructureError || ev.Status == verification.StatusCancelled {
				b.ReadyToApply = false
			}
		}
		if !anyFreshPass {
			b.ReadyToApply = false
		}
	} else {
		b.ReadyToApply = false
		b.RemainingRisks = append(b.RemainingRisks, "no verification evidence recorded yet")
	}

	for _, rf := range b.RiskFlags {
		if rf.Severity == "high" {
			b.RemainingRisks = append(b.RemainingRisks, fmt.Sprintf("[%s] %s (%s)", rf.Kind, rf.Message, rf.Location))
		}
	}
	return b
}

func reconcileCriterion(c verification.Criterion, all []verification.Evidence, candSnap string) CriterionResult {
	var best *verification.Evidence
	for i := range all {
		ev := &all[i]
		if ev.CriterionID != c.ID {
			continue
		}
		// Prefer the latest runtime-observed entry matching the current candidate.
		if best == nil {
			best = ev
			continue
		}
		curMatch := candSnap != "" && ev.CandidateSnapshotID == candSnap
		bestMatch := candSnap != "" && best.CandidateSnapshotID == candSnap
		if curMatch && !bestMatch {
			best = ev
			continue
		}
		if curMatch == bestMatch && !ev.FinishedAt.Before(best.FinishedAt) {
			best = ev
		}
	}
	if best == nil {
		return CriterionResult{
			CriterionID: c.ID,
			Title:       c.Title,
			Required:    c.Required,
			Status:      verification.StatusSkipped,
			Summary:     "NOT RUN",
			Fresh:       false,
		}
	}
	fresh := (candSnap == "" || best.CandidateSnapshotID == candSnap) && best.Status != verification.StatusStale
	status := best.Status
	if !fresh && status != verification.StatusStale {
		status = verification.StatusStale
	}
	return CriterionResult{
		CriterionID: c.ID,
		Title:       c.Title,
		Required:    c.Required,
		Status:      status,
		Provenance:  best.Provenance,
		Summary:     best.Summary,
		EvidenceID:  best.ID,
		Fresh:       fresh,
	}
}
