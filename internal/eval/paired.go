package eval

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
)

// Pair keeps both strategies under one task identity, model and budget.
// Imported scores are descriptive statistics, never delivery evidence.
type Pair struct {
	ID      string      `json:"id"`
	Base    string      `json:"base"`
	Model   string      `json:"model"`
	Budget  string      `json:"budget"`
	Control Observation `json:"control"`
	Trial   Observation `json:"trial"`
}

type Observation struct {
	Verdict     string   `json:"verdict"`
	Independent string   `json:"independent"`
	Tokens      *int     `json:"tokens"`
	CostUSD     *float64 `json:"cost_usd"`
	Millis      int      `json:"ms"`
	Regressions int      `json:"regressions"`
	Detected    int      `json:"detected"`
	Groups      int      `json:"groups"`
	Removed     int      `json:"removed"`
}

type PairedMetrics struct {
	Tasks         int      `json:"tasks"`
	Success       float64  `json:"success_rate"`
	False         float64  `json:"false_completion_rate"`
	Unknown       float64  `json:"unknown_rate"`
	AverageTokens *float64 `json:"mean_tokens"`
	AverageMillis float64  `json:"mean_ms"`
	Cost          *float64 `json:"cost_per_success_usd"`
	Detection     *float64 `json:"regression_detection_rate"`
	Reduction     *float64 `json:"removed_group_fraction"`
}

type Comparison struct {
	Control PairedMetrics `json:"control"`
	Trial   PairedMetrics `json:"trial"`
	Gains   int           `json:"gained_successes"`
	Losses  int           `json:"lost_successes"`
}

func (o Observation) success() bool { return o.Verdict == "satisfied" && o.Independent == "satisfied" }

func (o Observation) valid() bool {
	states := []string{"satisfied", "violated", "unknown"}
	return slices.Contains(states, o.Verdict) && slices.Contains(states, o.Independent) && o.Millis > 0 && (o.Tokens == nil || *o.Tokens >= 0) && (o.CostUSD == nil || *o.CostUSD >= 0 && *o.CostUSD <= 1e9) && o.Detected >= 0 && o.Detected <= o.Regressions && o.Removed >= 0 && o.Removed <= o.Groups
}

func ratio(n, d float64) *float64 {
	if d == 0 {
		return nil
	}
	v := n / d
	return &v
}

func metrics(items []Observation) PairedMetrics {
	m := PairedMetrics{Tasks: len(items)}
	n := float64(len(items))
	var tokens, usd, detected, regressions, removed, groups float64
	measuredTokens, measuredCost := true, true
	for _, o := range items {
		switch {
		case o.success():
			m.Success++
		case o.Verdict == "unknown" || o.Independent == "unknown":
			m.Unknown++
		case o.Verdict == "satisfied":
			m.False++
		}
		if o.Tokens == nil {
			measuredTokens = false
		} else {
			tokens += float64(*o.Tokens)
		}
		if o.CostUSD == nil {
			measuredCost = false
		} else {
			usd += *o.CostUSD
		}
		m.AverageMillis += float64(o.Millis)
		detected += float64(o.Detected)
		regressions += float64(o.Regressions)
		removed += float64(o.Removed)
		groups += float64(o.Groups)
	}
	if measuredTokens {
		m.AverageTokens = ratio(tokens, n)
	}
	if measuredCost {
		m.Cost = ratio(usd, m.Success)
	}
	m.Success /= n
	m.False /= n
	m.Unknown /= n
	m.AverageMillis /= n
	m.Detection = ratio(detected, regressions)
	m.Reduction = ratio(removed, groups)
	return m
}

func ComparePairs(reader io.Reader) (Comparison, error) {
	var pairs []Pair
	var r Comparison
	const limit = 8 << 20
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil || len(data) > limit {
		return r, fmt.Errorf("expected paired measurements up to 8 MiB")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&pairs); err != nil {
		return r, err
	}
	if dec.Decode(new(any)) != io.EOF || len(pairs) == 0 {
		return r, fmt.Errorf("expected one non-empty array of pairs")
	}
	seen := map[string]bool{}
	var a, b []Observation
	for i, p := range pairs {
		if p.ID == "" || p.Base == "" || p.Model == "" || p.Budget == "" || seen[p.ID] || !p.Control.valid() || !p.Trial.valid() || p.Control.Regressions != p.Trial.Regressions {
			return r, fmt.Errorf("invalid or duplicate pair %d", i+1)
		}
		seen[p.ID] = true
		a = append(a, p.Control)
		b = append(b, p.Trial)
		if p.Control.success() != p.Trial.success() {
			if p.Trial.success() {
				r.Gains++
			} else {
				r.Losses++
			}
		}
	}
	r.Control = metrics(a)
	r.Trial = metrics(b)
	return r, nil
}
