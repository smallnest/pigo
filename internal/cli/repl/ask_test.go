package repl

import (
	"bufio"
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/smallnest/pigo/internal/plugin"
)

func TestReplAskerPicksByNumberAndText(t *testing.T) {
	opts := []plugin.AskOption{{Label: "alpha", Description: "first"}, {Label: "beta"}}
	cases := []struct {
		input string
		want  plugin.AskResponse
	}{
		{"2\n", plugin.AskResponse{Answer: "beta"}},
		{"1,2\n", plugin.AskResponse{Answer: "alpha, beta"}},
		{"own words\n", plugin.AskResponse{Answer: "own words"}},
		{"\n", plugin.AskResponse{Cancelled: true}},
		{"", plugin.AskResponse{Cancelled: true}},
	}
	for _, tc := range cases {
		var out strings.Builder
		asker := replAsker(bufio.NewReader(strings.NewReader(tc.input)), &out, &sync.Mutex{})
		got, err := asker(context.Background(), plugin.AskRequest{Header: "Pick", Question: "Which one?", Options: opts})
		if err != nil {
			t.Fatalf("asker: %v", err)
		}
		if got != tc.want {
			t.Errorf("input %q: got %+v, want %+v", tc.input, got, tc.want)
		}
		if !strings.Contains(out.String(), "Which one?") || !strings.Contains(out.String(), "1. alpha - first") {
			t.Errorf("prompt missing question/options:\n%s", out.String())
		}
	}
}

func TestReplAskerCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	asker := replAsker(bufio.NewReader(strings.NewReader("answer\n")), &strings.Builder{}, &sync.Mutex{})
	got, err := asker(ctx, plugin.AskRequest{Question: "q"})
	if err != nil || !got.Cancelled {
		t.Fatalf("got %+v, %v; want cancelled", got, err)
	}
}
