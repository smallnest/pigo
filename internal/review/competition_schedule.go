package review

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/smallnest/pigo/internal/verification"
	"github.com/smallnest/pigo/internal/workspace"
)

type Schedule struct {
	Risk            string   `json:"risk"`
	Reasons         []string `json:"reasons"`
	Initial         int      `json:"initial"`
	Limit           int      `json:"limit"`
	TokensPerWorker int      `json:"tokens_per_worker"`
	Escalated       bool     `json:"escalated"`
}

type worker struct {
	Implementer
	agent bool
}

func planWorkers(o CompetitionOptions, baselineFailed bool) ([]worker, *Schedule, error) {
	var pool []worker
	for _, m := range o.Models {
		pool = append(pool, worker{m, false})
	}
	for _, m := range o.Agents {
		pool = append(pool, worker{m, true})
	}
	n := len(o.Refs) + len(pool)
	if n > 4 || n < 2 && !o.Adaptive || o.Adaptive && len(pool) == 0 {
		return nil, nil, fmt.Errorf("expected 2–4 inputs or --adaptive with at least one model or agent")
	}
	minBudget := 256
	if len(o.Agents) > 0 {
		minBudget = max(minBudget, 128*o.Turns)
	}
	if !o.Adaptive {
		if o.MaxTokens < minBudget*len(pool) {
			return nil, nil, fmt.Errorf("need at least %d requested output tokens per worker", minBudget)
		}
		return pool, nil, nil
	}
	// Only duplicate a single explicitly authorized connection. When several
	// are provided they form an ordered pool. Git candidates are never dropped.
	capacity := min(4-len(o.Refs), o.MaxTokens/minBudget)
	if o.Timeout < 15*time.Second {
		capacity = min(capacity, 1)
	} else if o.Timeout < time.Minute {
		capacity = min(capacity, 2)
	}
	if capacity <= 0 {
		return nil, nil, fmt.Errorf("insufficient adaptive budget")
	}
	if len(pool) == 1 {
		for len(pool) < capacity {
			pool = append(pool, pool[0])
		}
	}
	pool = pool[:min(len(pool), capacity)]
	s := &Schedule{Risk: "low", Limit: len(pool), TokensPerWorker: o.MaxTokens / len(pool)}
	task := strings.ToLower(o.Task + " " + strings.Join(o.Files, " "))
	contains := func(terms ...string) bool {
		return slices.ContainsFunc(terms, func(x string) bool { return strings.Contains(task, x) })
	}
	wanted := 1
	if len(o.Files) > 1 || o.Contract != nil || o.Deep || contains("api", "refactor", "重构", "兼容", "interface") {
		s.Risk = "medium"
		wanted = 2
		s.Reasons = append(s.Reasons, "cross-file, interface or contract work")
	}
	if contains("race", "lock", "concurr", "auth", "payment", "migration", "security", "并发", "锁", "支付", "权限", "一致性", "迁移") {
		s.Risk = "high"
		wanted = 3
		s.Reasons = append(s.Reasons, "concurrency, data or trust boundary")
	}
	if baselineFailed {
		wanted = max(wanted, 2)
		if s.Risk == "low" {
			s.Risk = "medium"
		}
		s.Reasons = append(s.Reasons, "base check failed")
	}
	if o.Fuse || o.Challenge != nil || o.Selection.Prefer != "" || o.Selection.Pareto {
		wanted = max(wanted, 2)
		s.Reasons = append(s.Reasons, "comparison requested")
	}
	if len(s.Reasons) == 0 {
		s.Reasons = append(s.Reasons, "local scoped change")
	}
	s.Initial = min(max(1, wanted-len(o.Refs)), s.Limit)
	if s.Initial+len(o.Refs) < wanted {
		s.Reasons = append(s.Reasons, "limited by time, tokens or connections")
	}
	if o.Fuse && s.Initial+len(o.Refs) < 2 {
		return nil, nil, fmt.Errorf("insufficient budget for --fuse")
	}
	return pool, s, nil
}

// All members of a wave finish. No accepted candidate cancels a peer.
func (j *competitionJudge) round(ctx context.Context, o CompetitionOptions, r *CompetitionReport, snaps []*workspace.Baseline, workers []worker, sources []implementationSource, first, last int) {
	start := max(first, len(o.Refs))
	n := last - start
	if n > 0 {
		deadline, _ := ctx.Deadline()
		budget := time.Until(deadline) / 2
		waves := (n + o.Parallel - 1) / o.Parallel
		generation, stop := context.WithTimeout(ctx, budget)
		competitionBatch(n, o.Parallel, func(k int) {
			i := k + start
			index := i - len(o.Refs)
			w := workers[index]
			c := &r.Candidates[i]
			turn, cancel := context.WithTimeout(generation, budget/time.Duration(waves))
			defer cancel()
			cap := o.MaxTokens / len(workers)
			if w.agent {
				snaps[i] = j.develop(turn, c, w.Implementer, index, o.Task, sources, o.Turns, cap)
			} else {
				snaps[i] = c.generate(turn, j.base, w.Implementer, index, o.Task, sources, cap)
			}
		})
		stop()
	}
	deadline, _ := ctx.Deadline()
	waves := (last - first + o.Parallel - 1) / o.Parallel
	allowance := time.Until(deadline) / time.Duration(waves)
	competitionBatch(last-first, o.Parallel, func(k int) {
		i := first + k
		if snaps[i] == nil {
			return
		}
		c := &r.Candidates[i]
		c.Snapshot = snaps[i].ID
		turn, cancel := context.WithTimeout(ctx, allowance)
		defer cancel()
		if err := j.evaluate(turn, c, snaps[i], o.Files); err != nil {
			c.Reason = err.Error()
		}
	})
}

func (j *competitionJudge) compete(ctx context.Context, o CompetitionOptions, r *CompetitionReport, snaps []*workspace.Baseline, workers []worker, sources []implementationSource) []*workspace.Baseline {
	end := len(snaps)
	if s := r.Schedule; s != nil {
		if slices.ContainsFunc(r.BaselineChecks, func(e verification.Evidence) bool { return e.Status == verification.StatusFailed }) {
			if _, updated, err := planWorkers(o, true); err == nil {
				r.Schedule = updated
			}
		}
		end = len(o.Refs) + r.Schedule.Initial
	}
	j.round(ctx, o, r, snaps, workers, sources, 0, end)
	if end < len(snaps) && ctx.Err() == nil && !slices.ContainsFunc(r.Candidates[:end], func(c Competitor) bool { return c.Verdict == "satisfied" || c.Verdict == "pending" }) {
		r.Schedule.Escalated = true
		r.Schedule.Reasons = append(r.Schedule.Reasons, "no validated solution in initial wave")
		j.round(ctx, o, r, snaps, workers, sources, end, end+1)
		end++
	}
	r.Candidates = r.Candidates[:end]
	snaps = snaps[:end]
	if o.Fuse {
		snaps = j.fuse(ctx, r, snaps, o, sources)
	}
	return snaps
}
