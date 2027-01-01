package review

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Strategy describes scheduling only. It cannot change an assertion, grant
// access to a connection or authorize a command.
type Strategy struct {
	Risk     string   `json:"risk"`
	Category string   `json:"category"`
	Reasons  []string `json:"reasons"`
	Deep     bool     `json:"deep"`
	Workers  int      `json:"desired_workers"`
	Trials   int      `json:"max_trials"`
	Tokens   int      `json:"max_output_tokens"`
	History  int      `json:"history_samples"`
}

func classify(task string, files []string, contract, deep bool) Strategy {
	s := Strategy{Risk: "low", Category: "local", Workers: 1, Trials: 16, Tokens: 2048, Deep: deep}
	text := strings.ToLower(task + " " + strings.Join(files, " "))
	contains := func(terms ...string) bool {
		return slices.ContainsFunc(terms, func(term string) bool { return strings.Contains(text, term) })
	}
	switch {
	case contains("refund", "payment", "balance", "invoice", "billing", "退款", "支付", "金额", "账单", "余额", "转账"):
		s.Category = "money"
	case contains("race", "lock", "concurr", "atomic", "deadlock", "并发", "锁", "一致性", "幂等"):
		s.Category = "concurrency"
	case contains("auth", "permission", "security", "credential", "secret", "token", "权限", "授权", "登录", "安全"):
		s.Category = "access"
	case contains("migration", "schema", "database", "delete", "删除", "迁移", "数据库"):
		s.Category = "data"
	case len(files) > 1 || contract || deep || contains("api", "interface", "refactor", "重构", "兼容", "接口"):
		s.Risk = "medium"
		s.Category = "integration"
		s.Workers = 2
		s.Trials = 32
		s.Tokens = 4096
	}
	if s.Category != "local" && s.Category != "integration" {
		s.Risk = "high"
		s.Workers = 3
		s.Deep = true
		s.Trials = 48
		s.Tokens = 8192
	}
	s.Reasons = []string{"task and source scope: " + s.Category}
	return s
}

func (s *Strategy) learn(rows []Experience) {
	var failures, exhausted int
	for _, row := range rows {
		if row.Category != s.Category {
			continue
		}
		s.History++
		if row.Verdict == "violated" {
			failures++
		}
		if row.Exhausted {
			exhausted++
		}
		if s.History == 12 {
			break
		}
	}
	if s.History < 3 {
		return
	}
	if failures >= 2 && failures*2 >= s.History {
		s.Deep = true
		s.Workers = min(4, s.Workers+1)
		s.Tokens = max(4096, s.Tokens)
		s.Reasons = append(s.Reasons, fmt.Sprintf("%d/%d recent comparable tasks violated checks; request deeper verification", failures, s.History))
	}
	if exhausted >= 2 {
		s.Trials *= 2
		s.Reasons = append(s.Reasons, "prior counterfactual runs exhausted their budget")
	}
}

func planTask(o AutoOptions, rows []Experience) (Strategy, error) {
	s := classify(o.Task, o.Files, o.Contract != nil, o.Deep)
	s.learn(rows)
	if o.Timeout < time.Minute {
		s.Workers = min(s.Workers, 2)
		s.Trials = min(s.Trials, 12)
		s.Reasons = append(s.Reasons, "short time budget")
	}
	if o.Timeout < 15*time.Second {
		s.Workers = 1
	}
	if o.MaxRuns < 5 || o.MaxRuns > 512 || o.MaxTokens < 0 || o.MaxTokens > 65536 || o.Timeout <= 0 || o.OutputPrice < 0 || o.OutputPrice > 1000000 || o.CostLimit < 0 || o.CostLimit > 1000000 || o.CostLimit > 0 && o.OutputPrice == 0 {
		return s, fmt.Errorf("invalid timeout, trials, output tokens or price budget")
	}
	if o.Resume {
		s.Trials = o.MaxRuns
		s.Reasons = append(s.Reasons, "use the requested trial budget on resume")
	} else {
		s.Trials = min(s.Trials, o.MaxRuns)
	}
	s.Tokens = min(s.Tokens, o.MaxTokens)
	if o.CostLimit > 0 {
		s.Tokens = min(s.Tokens, int(min(float64(s.Tokens), o.CostLimit*1000/o.OutputPrice)))
	}
	if len(o.Agents) == 0 {
		s.Tokens = 0
	} else if s.Tokens < 512 {
		return s, fmt.Errorf("budget cannot fund one 4-turn worker (512 output tokens)")
	}
	for _, f := range o.Files {
		if !filepath.IsLocal(f) {
			return s, fmt.Errorf("invalid source path %q", f)
		}
	}
	return s, nil
}
