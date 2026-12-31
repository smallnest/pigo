// This file adapts the line-based REPL's terminal into the plugin ui/ask
// handler: the question and its numbered choices print above the prompt, and
// the next line from the shared input reader is the answer. An empty line
// cancels. A numeric answer selects that option; several numbers separated by
// commas select several options for a multiSelect question.
package repl

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"

	"github.com/smallnest/pigo/internal/plugin"
)

func replAsker(in *bufio.Reader, out io.Writer, mu *sync.Mutex) plugin.Asker {
	return func(ctx context.Context, req plugin.AskRequest) (plugin.AskResponse, error) {
		if mu != nil {
			mu.Lock()
			defer mu.Unlock()
		}
		if err := ctx.Err(); err != nil {
			return plugin.AskResponse{Cancelled: true}, nil
		}
		if req.Header != "" {
			fmt.Fprintf(out, "\n[%s]\n", req.Header)
		}
		fmt.Fprintf(out, "%s\n", req.Question)
		for i, opt := range req.Options {
			line := fmt.Sprintf("  %d. %s", i+1, opt.Label)
			if opt.Description != "" {
				line += " - " + opt.Description
			}
			fmt.Fprintln(out, line)
		}
		if req.MultiSelect {
			fmt.Fprint(out, "Answer with numbers or text, comma-separated (empty to cancel): ")
		} else {
			fmt.Fprint(out, "Answer with a number or text (empty to cancel): ")
		}
		line, err := in.ReadString('\n')
		answer := strings.TrimSpace(line)
		if answer == "" {
			if err != nil && ctx.Err() != nil {
				return plugin.AskResponse{Cancelled: true}, nil
			}
			return plugin.AskResponse{Cancelled: true}, nil
		}
		return plugin.AskResponse{Answer: resolveAskAnswer(answer, req.Options)}, nil
	}
}

// resolveAskAnswer maps comma-separated option numbers to their labels; any
// other text (or a single out-of-range number) is returned unchanged.
func resolveAskAnswer(answer string, options []plugin.AskOption) string {
	if len(options) == 0 {
		return answer
	}
	parts := strings.Split(answer, ",")
	labels := make([]string, 0, len(parts))
	for _, part := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || n < 1 || n > len(options) {
			return answer
		}
		labels = append(labels, options[n-1].Label)
	}
	return strings.Join(labels, ", ")
}
