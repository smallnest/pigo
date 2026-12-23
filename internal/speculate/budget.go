// Package speculate implements hypothesis-first speculative search with shared
// budgets, reserved verification capacity, shared fact boards, and independent
// frozen-plan verification (docs/design-semantic-sandbox-review.md §4.6).
//
// It NEVER ranks branches by test count or AST delta, NEVER uses weak early
// stops, and NEVER auto-overwrites the user's main workspace.
package speculate

import (
	"errors"
	"fmt"
	"sync"
	"time"
)

// ErrBudgetExhausted is returned when a worker or probe attempts to spend past
// the non-reserved task budget.
var ErrBudgetExhausted = errors.New("speculate: task budget exhausted")

// Budget caps shared resources across planning, probes, worker branches, and
// reserved final verification.
type Budget struct {
	MaxInputTokens  int64         `json:"max_input_tokens"`
	MaxOutputTokens int64         `json:"max_output_tokens"`
	MaxCostUSD      float64       `json:"max_cost_usd"`
	MaxWallTime     time.Duration `json:"max_wall_time"`
	MaxToolCalls    int           `json:"max_tool_calls"`
	MaxParallelism  int           `json:"max_parallelism"`
	// VerificationReserveFraction reserves this fraction (0..0.5) of token/cost
	// budget exclusively for independent verification so workers can never
	// exhaust the budget needed to verify candidates.
	VerificationReserveFraction float64 `json:"verification_reserve_fraction"`
}

// DefaultBudget returns conservative defaults suitable for dual-branch search.
func DefaultBudget() Budget {
	return Budget{
		MaxInputTokens:              120_000,
		MaxOutputTokens:             24_000,
		MaxCostUSD:                  2.00,
		MaxWallTime:                 5 * time.Minute,
		MaxToolCalls:                80,
		MaxParallelism:              2,
		VerificationReserveFraction: 0.20,
	}
}

// Usage records consumed resources.
type Usage struct {
	InputTokens  int64         `json:"input_tokens"`
	OutputTokens int64         `json:"output_tokens"`
	CostUSD      float64       `json:"cost_usd"`
	ToolCalls    int           `json:"tool_calls"`
	Elapsed      time.Duration `json:"elapsed"`
}

// BudgetTracker enforces shared limits while protecting the verification reserve.
type BudgetTracker struct {
	budget    Budget
	startedAt time.Time

	mu   sync.Mutex
	used Usage
}

// NewBudgetTracker starts tracking consumption against b.
func NewBudgetTracker(b Budget) *BudgetTracker {
	if b.MaxParallelism <= 0 {
		b.MaxParallelism = 2
	}
	if b.VerificationReserveFraction < 0 {
		b.VerificationReserveFraction = 0
	}
	if b.VerificationReserveFraction > 0.5 {
		b.VerificationReserveFraction = 0.5
	}
	return &BudgetTracker{budget: b, startedAt: time.Now()}
}

func (bt *BudgetTracker) workerCap() (inTok, outTok int64, cost float64) {
	keep := 1.0 - bt.budget.VerificationReserveFraction
	inTok = int64(float64(bt.budget.MaxInputTokens) * keep)
	outTok = int64(float64(bt.budget.MaxOutputTokens) * keep)
	cost = bt.budget.MaxCostUSD * keep
	return
}

// ConsumeWorker charges resource usage to the non-reserved worker pool.
func (bt *BudgetTracker) ConsumeWorker(u Usage) error {
	bt.mu.Lock()
	defer bt.mu.Unlock()
	if bt.budget.MaxWallTime > 0 && time.Since(bt.startedAt) > bt.budget.MaxWallTime {
		return fmt.Errorf("%w: wall time exceeded", ErrBudgetExhausted)
	}
	inCap, outCap, costCap := bt.workerCap()
	if inCap > 0 && bt.used.InputTokens+u.InputTokens > inCap {
		return fmt.Errorf("%w: input token cap reached (reserve protected for verification)", ErrBudgetExhausted)
	}
	if outCap > 0 && bt.used.OutputTokens+u.OutputTokens > outCap {
		return fmt.Errorf("%w: output token cap reached (reserve protected for verification)", ErrBudgetExhausted)
	}
	if costCap > 0 && bt.used.CostUSD+u.CostUSD > costCap {
		return fmt.Errorf("%w: cost cap reached (reserve protected for verification)", ErrBudgetExhausted)
	}
	if bt.budget.MaxToolCalls > 0 && bt.used.ToolCalls+u.ToolCalls > bt.budget.MaxToolCalls {
		return fmt.Errorf("%w: tool call cap reached", ErrBudgetExhausted)
	}
	bt.used.InputTokens += u.InputTokens
	bt.used.OutputTokens += u.OutputTokens
	bt.used.CostUSD += u.CostUSD
	bt.used.ToolCalls += u.ToolCalls
	return nil
}

// ConsumeVerification charges resource usage against the total budget,
// including the reserved verification slice.
func (bt *BudgetTracker) ConsumeVerification(u Usage) error {
	bt.mu.Lock()
	defer bt.mu.Unlock()
	if bt.budget.MaxInputTokens > 0 && bt.used.InputTokens+u.InputTokens > bt.budget.MaxInputTokens {
		return fmt.Errorf("%w: total input tokens exceeded", ErrBudgetExhausted)
	}
	if bt.budget.MaxOutputTokens > 0 && bt.used.OutputTokens+u.OutputTokens > bt.budget.MaxOutputTokens {
		return fmt.Errorf("%w: total output tokens exceeded", ErrBudgetExhausted)
	}
	if bt.budget.MaxCostUSD > 0 && bt.used.CostUSD+u.CostUSD > bt.budget.MaxCostUSD {
		return fmt.Errorf("%w: total cost exceeded", ErrBudgetExhausted)
	}
	bt.used.InputTokens += u.InputTokens
	bt.used.OutputTokens += u.OutputTokens
	bt.used.CostUSD += u.CostUSD
	bt.used.ToolCalls += u.ToolCalls
	return nil
}

// Snapshot returns current cumulative usage.
func (bt *BudgetTracker) Snapshot() Usage {
	bt.mu.Lock()
	defer bt.mu.Unlock()
	u := bt.used
	u.Elapsed = time.Since(bt.startedAt)
	return u
}

// Summary formats a compact human-readable budget report.
func (bt *BudgetTracker) Summary() string {
	u := bt.Snapshot()
	return fmt.Sprintf("in=%d/%d out=%d/%d cost=$%.3f/$%.2f tools=%d/%d elapsed=%s",
		u.InputTokens, bt.budget.MaxInputTokens,
		u.OutputTokens, bt.budget.MaxOutputTokens,
		u.CostUSD, bt.budget.MaxCostUSD,
		u.ToolCalls, bt.budget.MaxToolCalls,
		u.Elapsed.Truncate(time.Millisecond))
}
