package behaviorcmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"github.com/smallnest/pigo/internal/eval"
	"github.com/smallnest/pigo/internal/review"
	"github.com/spf13/pflag"
)

func RunBench(args []string, out, diag io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return invocation{}.bench(ctx, args, out, diag)
}

func (cmd invocation) bench(ctx context.Context, args []string, out, diag io.Writer) int {
	f := pflag.NewFlagSet("pigo bench", pflag.ContinueOnError)
	f.SetOutput(diag)
	pairs := f.String("pairs", "", "summarize paired observations offline as JSON (no execution)")
	var cwd string
	cmd.project(f, &cwd)
	ref := f.String("ref", "HEAD", "first-parent history starting point")
	count := f.Int("count", 30, "number of Go history pairs (1–100)")
	budget := f.Duration("timeout", time.Minute, "time per policy and per held-out replay")
	approve := f.Bool("approve", false, "trust historical revisions and execute their tests")
	asJSON := f.Bool("json", false, "include both test partitions and per-task outcomes")
	f.Usage = func() {
		fmt.Fprintln(diag, "Usage: pigo bench [flags] — compare a source omission with fallback to the historical implementation")
		f.PrintDefaults()
	}
	if err := cmd.parse(f, args); errors.Is(err, pflag.ErrHelp) {
		return 0
	} else if err != nil {
		fmt.Fprintln(diag, err)
		return 2
	} else if f.NArg() != 0 {
		f.Usage()
		return 2
	}
	root, err := filepath.Abs(cwd)
	if err == nil {
		root, err = filepath.EvalSymlinks(root)
	}
	if err != nil {
		fmt.Fprintln(diag, err)
		return 2
	}
	if f.Changed("pairs") {
		if *pairs == "" || f.Changed("ref") || f.Changed("count") || f.Changed("timeout") || *approve {
			f.Usage()
			return 2
		}
		file := *pairs
		if !filepath.IsAbs(file) {
			file = filepath.Join(root, file)
		}
		in, err := os.Open(file)
		if err != nil {
			fmt.Fprintln(diag, err)
			return 2
		}
		defer in.Close()
		r, err := eval.ComparePairs(in)
		if err == nil {
			err = json.NewEncoder(out).Encode(r)
		}
		if err != nil {
			fmt.Fprintln(diag, err)
			return 2
		}
		return 0
	}
	if !*approve && !cmd.trusted(root) {
		fmt.Fprintln(diag, "review historical code before using --approve")
		return 2
	}
	r, err := review.EvaluateHistory(ctx, root, *ref, *count, *budget)
	if err != nil {
		fmt.Fprintln(diag, err)
		return 2
	}
	if *asJSON {
		err = json.NewEncoder(out).Encode(r)
	} else {
		fmt.Fprintf(out, "Go history %s · %d/%d paired tasks · no models\n", r.Revision, len(r.Pairs), r.Requested)
		for _, p := range r.Pairs {
			fmt.Fprintf(out, "%.10s %q single %s/%s adaptive %s/%s\n", p.Commit, p.Omission, p.First.Check, p.First.Independent, p.Adaptive.Check, p.Adaptive.Independent)
		}
		for i, s := range []review.ReplayStats{r.Single, r.Adaptive} {
			fmt.Fprintf(out, "%s · %d/%d passed · %d false deliveries · %d rejected · %d unknown · mean %s\n", []string{"single", "adaptive"}[i], s.Passed, s.Tasks, s.FalseDelivery, s.Rejected, s.Unknown, s.Elapsed/time.Duration(s.Tasks))
		}
	}
	if err != nil {
		fmt.Fprintln(diag, err)
		return 2
	}
	if len(r.Pairs) < *count {
		return 1
	}
	return 0
}
