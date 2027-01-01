package review

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"
)

// Version is the wire format. Revision tracks reviewed edits to one document.
// Identity deliberately excludes the expected value so changing an expectation
// cannot masquerade as adding a new scenario.
type ContractEvent struct {
	Revision    int    `json:"revision"`
	ID          string `json:"id"`
	Action      string `json:"action"`
	Reason      string `json:"reason"`
	Replacement string `json:"replacement,omitempty"`
	Previous    any    `json:"previous,omitempty"`
}

type ContractEntry struct {
	ID          string `json:"id"`
	Scenario    string `json:"scenario"`
	Expected    any    `json:"expected"`
	Status      string `json:"status"`
	Replacement string `json:"replacement,omitempty"`
}

type ContractInventory struct {
	Revision int             `json:"revision"`
	Entries  []ContractEntry `json:"entries"`
	History  []ContractEvent `json:"history,omitempty"`
}

func ruleID(parts ...any) string {
	data, _ := json.Marshal(parts)
	return fmt.Sprintf("rule-%x", sha256.Sum256(data))[:21]
}
func (c BehaviorCase) id() string    { return ruleID("case", c.Path, c.Function, c.Args) }
func (r ObservationRule) id() string { return ruleID("observation", r.Check, r.Case) }

func (c *BehaviorContract) inventory() (*ContractInventory, error) {
	inv := &ContractInventory{Revision: max(1, c.Revision), History: c.History}
	for _, item := range c.Cases {
		args, _ := json.Marshal(item.Args)
		inv.Entries = append(inv.Entries, ContractEntry{ID: item.id(), Scenario: fmt.Sprintf("%s %s(%s)", item.Path, item.Function, args[1:len(args)-1]), Expected: item.Expected, Status: "active"})
	}
	for _, item := range c.Observations {
		inv.Entries = append(inv.Entries, ContractEntry{ID: item.id(), Scenario: item.Check + "/" + item.Case, Expected: item.Expected, Status: "active"})
	}
	entries := map[string]*ContractEntry{}
	for i := range inv.Entries {
		entry := &inv.Entries[i]
		if entries[entry.ID] != nil {
			return nil, fmt.Errorf("duplicate contract identity %s", entry.ID)
		}
		entries[entry.ID] = entry
	}
	rev := 1
	seen := map[string]int{}
	for _, event := range c.History {
		e := entries[event.ID]
		if e == nil || event.Revision < 2 || event.Revision < rev || event.Revision > rev+1 || seen[event.ID] == event.Revision || strings.TrimSpace(event.Reason) == "" || len(event.Reason) > 1024 || strings.IndexFunc(event.Reason, unicode.IsControl) >= 0 {
			return nil, fmt.Errorf("invalid history at revision %d for %q", event.Revision, event.ID)
		}
		rev = event.Revision
		if event.Replacement != "" && event.Action != "deprecate" {
			return nil, fmt.Errorf("replacement belongs to deprecation")
		}
		switch event.Action {
		case "add", "change":
			if e.Status != "active" || event.Action == "add" && seen[event.ID] != 0 {
				return nil, fmt.Errorf("cannot %s %s", event.Action, event.ID)
			}
		case "deprecate":
			if e.Status != "active" {
				return nil, fmt.Errorf("only active rules can be deprecated")
			}
			if event.Replacement != "" {
				next := entries[event.Replacement]
				if next == nil || next == e || next.Status != "active" {
					return nil, fmt.Errorf("replacement must be another active rule")
				}
			}
			e.Status, e.Replacement = "deprecated", event.Replacement
		case "retire":
			if e.Status != "deprecated" {
				return nil, fmt.Errorf("deprecate %s before retirement", e.ID)
			}
			e.Status = "retired"
		default:
			return nil, fmt.Errorf("unknown history action %q", event.Action)
		}
		seen[event.ID] = rev
	}
	if c.Revision < 0 || inv.Revision != rev {
		return nil, fmt.Errorf("revision and history disagree")
	}
	return inv, nil
}

func (c *BehaviorContract) Inventory() *ContractInventory {
	inv, _ := c.inventory() // ReadBehaviorContract validates all history transitions.
	return inv
}

func (c *BehaviorContract) activeRules() (*BehaviorContract, []string, []string) {
	copy := *c
	var deprecated, retired []string
	for _, e := range c.Inventory().Entries {
		switch e.Status {
		case "deprecated":
			deprecated = append(deprecated, e.ID)
		case "retired":
			retired = append(retired, e.ID)
		}
	}
	copy.Cases = slices.DeleteFunc(slices.Clone(c.Cases), func(x BehaviorCase) bool { return slices.Contains(retired, x.id()) })
	copy.Observations = slices.DeleteFunc(slices.Clone(c.Observations), func(x ObservationRule) bool { return slices.Contains(retired, x.id()) })
	return &copy, deprecated, retired
}

// EditBehaviorContract returns a new document. Evolve merges a draft without
// silently deleting obligations absent from that draft.
func EditBehaviorContract(current, draft *BehaviorContract, action, id, reason, replacement string) (*BehaviorContract, error) {
	if err := current.validate(); err != nil {
		return nil, err
	}
	inv := current.Inventory()
	next := &BehaviorContract{Version: 1, Revision: inv.Revision + 1, History: slices.Clone(current.History), Cases: slices.Clone(current.Cases), Observations: slices.Clone(current.Observations)}
	event := ContractEvent{Revision: next.Revision, Action: action, ID: id, Reason: strings.TrimSpace(reason), Replacement: replacement}
	switch action {
	case "deprecate", "retire":
		next.History = append(next.History, event)
	case "evolve":
		if draft == nil {
			return nil, fmt.Errorf("missing contract draft")
		}
		if err := draft.validate(); err != nil {
			return nil, err
		}
		if len(draft.History) > 0 || (len(draft.Cases) > 0) != (len(current.Cases) > 0) {
			return nil, fmt.Errorf("use a fresh draft of the same contract type")
		}
		positions := map[string]int{}
		for i, entry := range inv.Entries {
			positions[entry.ID] = i
		}
		for i, item := range draft.Inventory().Entries {
			change := event
			change.ID = item.ID
			if j, exists := positions[item.ID]; exists {
				old := inv.Entries[j]
				if old.Status != "active" {
					return nil, fmt.Errorf("cannot evolve %s rule %s", old.Status, old.ID)
				}
				if sameValue(old.Expected, item.Expected) {
					continue
				}
				change.Action, change.Previous = "change", old.Expected
				if len(next.Cases) > 0 {
					next.Cases[j] = draft.Cases[i]
				} else {
					next.Observations[j] = draft.Observations[i]
				}
			} else {
				change.Action = "add"
				if len(next.Cases) > 0 {
					next.Cases = append(next.Cases, draft.Cases[i])
				} else {
					next.Observations = append(next.Observations, draft.Observations[i])
				}
			}
			next.History = append(next.History, change)
		}
		if len(next.History) == len(current.History) {
			return nil, fmt.Errorf("draft contains no changes")
		}
	default:
		return nil, fmt.Errorf("unknown contract action %q", action)
	}
	if err := next.validate(); err != nil {
		return nil, err
	}
	return next, nil
}

func sameValue(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

type CompatibilityChange struct {
	ID       string         `json:"id"`
	Kind     string         `json:"kind"`
	Breaking bool           `json:"breaking"`
	Before   *ContractEntry `json:"before,omitempty"`
	After    *ContractEntry `json:"after,omitempty"`
}

type CompatibilityReport struct {
	FromRevision int                   `json:"from_revision"`
	ToRevision   int                   `json:"to_revision"`
	Compatible   bool                  `json:"compatible"`
	Changes      []CompatibilityChange `json:"changes"`
}

// Compatibility is directional: will all previously guaranteed behavior
// still be checked? An intentional retirement is still a breaking change.
func CompareBehaviorContracts(old, next *BehaviorContract) *CompatibilityReport {
	a, b := old.Inventory(), next.Inventory()
	result := &CompatibilityReport{FromRevision: a.Revision, ToRevision: b.Revision, Compatible: true, Changes: []CompatibilityChange{}}
	add := func(id, kind string, breaking bool, from, to *ContractEntry) {
		result.Changes = append(result.Changes, CompatibilityChange{id, kind, breaking, from, to})
		if breaking {
			result.Compatible = false
		}
	}
	if len(b.History) < len(a.History) || len(a.History) > 0 && !sameValue(a.History, b.History[:len(a.History)]) {
		add("", "history_rewritten", true, nil, nil)
	}
	pending := map[string]*ContractEntry{}
	for i := range b.Entries {
		pending[b.Entries[i].ID] = &b.Entries[i]
	}
	for i := range a.Entries {
		prev := &a.Entries[i]
		now := pending[prev.ID]
		delete(pending, prev.ID)
		switch {
		case now == nil:
			add(prev.ID, "removed", true, prev, nil)
		case !sameValue(prev.Expected, now.Expected):
			add(prev.ID, "expectation_changed", true, prev, now)
		case prev.Status != now.Status:
			add(prev.ID, now.Status, now.Status != "deprecated", prev, now)
		}
	}
	for _, item := range b.Entries {
		if entry := pending[item.ID]; entry != nil {
			add(item.ID, "added", false, nil, entry)
		}
	}
	return result
}
