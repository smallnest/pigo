package review

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/smallnest/pigo/internal/verification"
	"github.com/smallnest/pigo/internal/workspace"
)

type DevelopmentStep struct {
	Action   string                `json:"action"`
	Snapshot string                `json:"snapshot_id,omitempty"`
	Status   []verification.Status `json:"test_status,omitempty"`
	Issue    string                `json:"issue,omitempty"`
}

// Each worker has private immutable overlays. Tests get a disposable tree at
// each turn so writes by a test cannot become part of the submitted patch.
func (j *competitionJudge) develop(ctx context.Context, c *Competitor, m Implementer, index int, task string, files []implementationSource, turns, budget int) *workspace.Baseline {
	c.Connection, c.Strategy = m.Connection, implementationStrategies[index]
	current := slices.Clone(files)
	snapshot := j.base
	var feedback any
	for turn := 0; turn < turns; turn++ {
		if ctx.Err() != nil {
			c.Reason = "development budget expired"
			return nil
		}
		request, _ := json.Marshal(map[string]any{"task": task, "strategy": c.Strategy, "files": current, "turns_left": turns - turn, "steps": c.Steps, "feedback": feedback})
		// Charge the requested cap even if the provider omits usage counters.
		limit := budget / (turns - turn)
		budget -= limit
		answer, err := m.Generate(ctx, string(request), limit)
		c.Model = answer.Model
		c.OutputTokens += answer.OutputTokens
		if ctx.Err() != nil || err != nil || answer.OutputTokens > limit || len(answer.Text) > 256<<10 {
			c.Reason = "development call failed or exceeded budget"
			return nil
		}
		var call struct {
			Action string          `json:"action"`
			File   *int            `json:"file"`
			Query  string          `json:"query"`
			Edits  json.RawMessage `json:"edits"`
		}
		if decodeBehavior(strings.NewReader(answer.Text), &call, true) != nil {
			call.Action = "invalid"
		}
		if call.Action == "" && len(call.Edits) > 0 {
			call.Action = "edit"
		}
		feedback = nil
		step := DevelopmentStep{Action: call.Action}
		switch call.Action {
		case "finish":
			if snapshot != j.base {
				c.Steps = append(c.Steps, step)
				return snapshot
			}
			step.Issue = "submit an edit first"
		case "read":
			if call.File == nil || *call.File < 0 || *call.File >= len(current) {
				step.Issue = "invalid source index"
			} else {
				feedback = current[*call.File]
			}
		case "search":
			if call.Query == "" || len(call.Query) > 128 {
				step.Issue = "invalid literal"
				break
			}
			var matches []string
			for i, src := range current {
				for line, text := range strings.Split(src.Content, "\n") {
					if len(matches) < 32 && strings.Contains(text, call.Query) {
						matches = append(matches, fmt.Sprintf("file %d line %d", i, line+1))
					}
				}
			}
			feedback = matches
		case "edit":
			next, e := applyEdits(snapshot, current, `{"edits":`+string(call.Edits)+"}")
			if e != nil {
				step.Issue = e.Error()
				break
			}
			nextFiles := slices.Clone(current)
			size := 0
			for i, f := range nextFiles {
				if overlay, ok := next.Files[f.repoPath]; ok {
					nextFiles[i].Content = string(overlay.Content)
				}
				size += len(nextFiles[i].Content)
				if sensitiveReviewText.MatchString(nextFiles[i].Content) {
					step.Issue = "sensitive content blocked"
				}
			}
			if size > 128<<10 {
				step.Issue = "source budget exceeded"
			}
			if step.Issue != "" {
				break
			}
			var changes []workspace.FileChange
			for i, f := range nextFiles {
				if f.Content != files[i].Content {
					changes = append(changes, workspace.FileChange{Path: f.repoPath, AfterBytes: []byte(f.Content), AfterMode: 0644, AfterKind: workspace.KindFile})
				}
			}
			snapshot, e = j.base.WithFiles(changes)
			if e != nil {
				c.Reason = e.Error()
				return nil
			}
			current = nextFiles
			fallthrough
		case "test":
			step.Snapshot = snapshot.ID
			if len(j.plan.Criteria) == 0 {
				step.Issue = "no project tests available"
				break
			}
			// No contract probes, logs, case names, or outputs go to a worker.
			plan := j.plan
			plan.ID = "development/" + plan.ID
			checks, e := runChecks(ctx, snapshot, j.scope, j.base.ID, plan, "development/"+snapshot.ID, nil)
			if e != nil {
				step.Issue = "development tests unavailable"
				break
			}
			for _, ev := range checks {
				step.Status = append(step.Status, ev.Status)
			}
		default:
			step.Action = "invalid"
			step.Issue = "expected read, search, edit, test or finish"
		}
		c.Steps = append(c.Steps, step)
	}
	if ctx.Err() != nil || snapshot == j.base {
		c.Reason = "agent produced no usable patch within budget"
		return nil
	}
	return snapshot
}
