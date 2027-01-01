package eval

import (
	"strings"
	"testing"
)

func TestComparePairs(t *testing.T) {
	data := `[{"id":"task1","base":"rev","model":"local","budget":"1m","control":{"verdict":"satisfied","independent":"violated","ms":24,"regressions":1},"trial":{"verdict":"satisfied","independent":"satisfied","ms":42,"regressions":1,"detected":1,"tokens":120,"cost_usd":0.25,"removed":1,"groups":2}}]`
	r, e := ComparePairs(strings.NewReader(data))
	if e != nil || r.Gains != 1 || r.Control.False != 1 || r.Control.AverageTokens != nil || r.Control.Cost != nil || *r.Trial.AverageTokens != 120 || *r.Trial.Reduction != .5 || *r.Trial.Cost != .25 || *r.Trial.Detection != 1 {
		t.Fatal(r, e)
	}
	for _, invalid := range []string{data + data, strings.Replace(data, "120", "-1", 1), data[:len(data)-1] + "," + data[1:], "[]"} {
		if _, e := ComparePairs(strings.NewReader(invalid)); e == nil {
			t.Fatal(invalid)
		}
	}
}
