package review

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/smallnest/pigo/internal/verification"
)

// Requirements contain selectors, never executable commands. Keep the frozen
// inputs separate from results so a repair cannot rewrite its acceptance bar.
type Requirement struct {
	Text       string `json:"text"`
	Source     string `json:"source"`
	Check      string `json:"check,omitempty"`
	Test       string `json:"test,omitempty"`
	Regression bool   `json:"regression,omitempty"`
}

type RequirementResult struct {
	Requirement
	Status    string `json:"status"`
	Reason    string `json:"reason"`
	Case      string `json:"case,omitempty"`
	Criterion string `json:"criterion,omitempty"`
	Before    string `json:"before,omitempty"`
	After     string `json:"after,omitempty"`
}

type Coverage struct {
	Total     int `json:"total"`
	Covered   int `json:"covered"`
	Satisfied int `json:"satisfied"`
	Violated  int `json:"violated"`
	Unknown   int `json:"unknown"`
}

type contract struct {
	id           string
	items        []Requirement
	configDigest string
}

var (
	testName       = regexp.MustCompile(`\b(?:Test[A-Z0-9_][a-zA-Z0-9_]*|test_[a-zA-Z0-9_]+)\b`)
	fixRequest     = regexp.MustCompile(`(?i)^(?:(?:please|请|帮我|请帮我)\s*)?(?:fix(?:es)?\b|bugfix\b|修复|修正|解决.{0,20}(?:问题|故障|错误))`)
	acceptanceLine = regexp.MustCompile(`(?i)^(?:验收(?:标准|条件|要求)?|acceptance(?: criteria)?)(?:\s*[:：]\s*(.*))?$`)
	constraint     = regexp.MustCompile(`(?i)(?:^|[，,。；;]\s*|\b)(?:确保|必须|不得|禁止|保证|不能|ensure\b|must\b)[^，,。；;]+`)
	bullet         = regexp.MustCompile(`^(?:[-*+] |[0-9]+[.、)]\s*)`)
)

func (c *contract) add(r Requirement) {
	if r.Text != "" && !slices.Contains(c.items, r) {
		c.items = append(c.items, r)
	}
}

// A bare checklist line is a manual requirement. An explicit binding works
// across languages, even for case names containing whitespace or punctuation.
func (c *contract) addLine(line, source, check string, regression bool) {
	if (source == "acceptance" || source == "checklist" || source == "task") && c.addExample(strings.TrimSuffix(line, "。")) {
		return
	}
	title, selector, bound := strings.Cut(line, "=>")
	title = strings.TrimSpace(title)
	if bound {
		selector = strings.TrimSpace(selector)
		if name, ok := strings.CutPrefix(selector, "fix:"); ok {
			regression = true
			selector = strings.TrimSpace(name)
		}
		if title == "" {
			title = line
		}
		c.add(Requirement{Text: title, Source: source, Check: check, Test: selector, Regression: regression && selector != ""})
		return
	}
	names := testName.FindAllString(title, -1)
	if len(names) == 0 {
		c.add(Requirement{Text: title, Source: source, Check: check})
		return
	}
	for _, name := range names {
		c.add(Requirement{Text: title, Source: source, Check: check, Test: name, Regression: regression})
	}
}

func taskContract(prompt string) contract {
	var c contract
	var names []string
	fixing := fixRequest.MatchString(strings.TrimSpace(prompt))
	inList, inCode := false, false
	for raw := range strings.SplitSeq(prompt, "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "```") {
			inCode = !inCode
			continue
		}
		if inCode || line == "" {
			continue
		}
		header := strings.TrimSpace(strings.TrimLeft(line, "#"))
		if m := acceptanceLine.FindStringSubmatch(header); m != nil {
			inList = true
			if m[1] != "" {
				c.addLine(m[1], "acceptance", "", false)
			}
			continue
		}
		if item, ok := strings.CutPrefix(line, "- [ ] "); ok {
			c.addLine(item, "checklist", "", false)
			continue
		}
		if inList && bullet.MatchString(line) {
			c.addLine(bullet.ReplaceAllString(line, ""), "acceptance", "", false)
			continue
		}
		inList = false
		for _, clause := range strings.FieldsFunc(line, func(r rune) bool { return strings.ContainsRune("，,。；;", r) }) {
			if c.addExample(clause) {
				continue
			}
			if !strings.HasPrefix(line, "The implementation plan above") {
				for _, part := range constraint.FindAllString(strings.TrimSpace(clause), -1) {
					c.addLine(part, "task", "", false)
				}
			}
			names = append(names, testName.FindAllString(clause, -1)...)
		}
	}
	for _, name := range names {
		if !slices.ContainsFunc(c.items, func(r Requirement) bool { return r.Test == name }) {
			c.add(Requirement{Text: name, Test: name, Source: "task", Regression: fixing})
		}
	}
	if fixing && !c.needsReplay() {
		var named []int
		for i, r := range c.items {
			if r.Test != "" {
				named = append(named, i)
			}
		}
		if len(named) == 1 && !slices.ContainsFunc(c.items, func(r Requirement) bool { return r.Source == "example" }) {
			c.items[named[0]].Regression = true
		} else {
			c.inferRepair()
		}
	}
	return c
}

func (c *contract) inferRepair() {
	c.add(Requirement{Text: "Reproduce a failing test and verify the fix", Source: "inferred", Regression: true})
}

func (c contract) needsReplay() bool {
	return slices.ContainsFunc(c.items, func(r Requirement) bool { return r.Regression })
}

func (c *contract) freeze(baseID, title string, cfg *projectChecks) {
	if cfg != nil {
		c.configDigest = cfg.digest
		for _, check := range cfg.Checks {
			for _, line := range check.Requirements {
				c.addLine(line, "project", "project/"+check.Name, false)
			}
		}
	}
	data, _ := json.Marshal([]any{baseID, title, c.configDigest, c.items})
	sum := sha256.Sum256(data)
	c.id = fmt.Sprintf("contract-%x", sum[:8])
}

// Project requirements apply precisely when their owning check is selected.
func (c contract) selected(checks []verification.Criterion) contract {
	var active []Requirement
	for _, r := range c.items {
		if r.Check == "" || slices.ContainsFunc(checks, func(item verification.Criterion) bool { return item.ID == r.Check }) {
			active = append(active, r)
		}
	}
	c.items = active
	return c
}

// ContractReminder guides the implementation without copying arbitrary project
// configuration or executable instructions into the model's context.
func (g *DeliveryGate) ContractReminder() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.allowed || g.active == nil || g.active.base == nil || !g.active.contract.needsReplay() {
		return ""
	}
	return "For this repair, use a focused regression test that fails on the starting code and passes after the change. Prefer a separate conventional test source file when adding a case. Keep existing tests and acceptance criteria intact. Report any missing evidence."
}
