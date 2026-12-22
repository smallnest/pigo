package tui

import "testing"

func TestIsBareOrderedListMarker(t *testing.T) {
	tests := []struct {
		src  string
		want bool
	}{
		{"2.", true},
		{" 2. ", true},
		{"12.", true},
		{"2. ", true},
		{"2", false},
		{"2. then more", false},
		{"a.", false},
		{".", false},
		{"2..", false},
		{"", false},
	}
	for _, tc := range tests {
		if got := isBareOrderedListMarker(tc.src); got != tc.want {
			t.Errorf("isBareOrderedListMarker(%q) = %v, want %v", tc.src, got, tc.want)
		}
	}
}
