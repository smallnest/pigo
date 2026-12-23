// Package eval implements the P0-01 benchmark harness measuring the four
// top-level v2 metrics: TaskSuccessRate, FalseCompletionRate,
// CostPerSuccessfulTask, and StaleEvidenceLeakage.
package eval

import (
	"context"
	"fmt"
	"time"
)

// TaskOutcome is the deterministic result of running one evaluation TaskCase.
type TaskOutcome struct {
	CaseID             string        `json:"case_id"`
	Category           string        `json:"category"`
	ClaimedComplete    bool          `json:"claimed_complete"`
	IndependentPassed  bool          `json:"independent_passed"`
	StaleEvidenceShown bool          `json:"stale_evidence_shown"`
	CostUSD            float64       `json:"cost_usd"`
	Elapsed            time.Duration `json:"elapsed"`
	Note               string        `json:"note,omitempty"`
}

// TaskCase executes one self-contained benchmark scenario.
type TaskCase struct {
	ID       string
	Category string
	Run      func(ctx context.Context) (TaskOutcome, error)
}

// SummaryMetrics aggregates the four top-level product metrics from a suite run.
type SummaryMetrics struct {
	TotalCases            int     `json:"total_cases"`
	PassedCases           int     `json:"passed_cases"`
	TaskSuccessRate       float64 `json:"task_success_rate"`
	FalseCompletionRate   float64 `json:"false_completion_rate"`
	CostPerSuccessfulTask float64 `json:"cost_per_successful_task"`
	StaleEvidenceLeakage  int     `json:"stale_evidence_leakage"`
}

// RunSuite executes all cases and computes SummaryMetrics.
func RunSuite(ctx context.Context, cases []TaskCase) ([]TaskOutcome, SummaryMetrics, error) {
	outcomes := make([]TaskOutcome, 0, len(cases))
	var (
		passed          int
		falseComplete   int
		totalCost       float64
		staleLeakCount  int
	)
	for _, tc := range cases {
		start := time.Now()
		oc, err := tc.Run(ctx)
		if err != nil {
			return outcomes, SummaryMetrics{}, fmt.Errorf("eval case %s: %w", tc.ID, err)
		}
		oc.CaseID = tc.ID
		oc.Category = tc.Category
		oc.Elapsed = time.Since(start)
		outcomes = append(outcomes, oc)

		totalCost += oc.CostUSD
		if oc.IndependentPassed {
			passed++
		}
		if oc.ClaimedComplete && !oc.IndependentPassed {
			falseComplete++
		}
		if oc.StaleEvidenceShown {
			staleLeakCount++
		}
	}

	m := SummaryMetrics{
		TotalCases:           len(cases),
		PassedCases:          passed,
		StaleEvidenceLeakage: staleLeakCount,
	}
	if len(cases) > 0 {
		m.TaskSuccessRate = float64(passed) / float64(len(cases))
		m.FalseCompletionRate = float64(falseComplete) / float64(len(cases))
	}
	if passed > 0 {
		m.CostPerSuccessfulTask = totalCost / float64(passed)
	}
	return outcomes, m, nil
}
