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
	"strings"
	"time"

	"github.com/spf13/pflag"

	"github.com/smallnest/pigo/internal/review"
)

const causeUsage = `Usage: pigo cause analyze [BASE [TARGET]] [flags]
       pigo cause minimize [BASE [TARGET]] [--out PATCH] [flags]
       pigo cause explain [REPORT.json | -]

Default BASE is HEAD. Omit TARGET for a snapshot of local changes.
Run only trusted code. Intermediate subsets can run arbitrary project code.
Exit 0 for completed analysis or confirmed single-deletion minimality, 1 for
no observed fix or incomplete evidence, 2 for usage or execution errors.
Explain reads saved JSON offline, default stdin.`

func RunCause(args []string, in io.Reader, out, diag io.Writer) int {
	if len(args) > 0 && (args[0] == "explain") {
		return invocation{}.cause(context.Background(), args, in, out, diag)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return invocation{}.cause(ctx, args, in, out, diag)
}

func (cmd invocation) cause(ctx context.Context, args []string, in io.Reader, out, diag io.Writer) int {
	fail := func(err error) int { fmt.Fprintln(diag, err); return 2 }
	if len(args) == 0 {
		fmt.Fprintln(diag, causeUsage)
		return 2
	}
	switch args[0] {
	case "help", "--help", "-h":
		fmt.Fprintln(out, causeUsage)
		return 0
	case "explain":
		if len(args) > 2 {
			return fail(errors.New(causeUsage))
		}
		if len(args) == 2 && args[1] != "-" {
			if args[1] == "--help" || args[1] == "-h" {
				fmt.Fprintln(out, causeUsage)
				return 0
			}
			f, err := os.Open(args[1])
			if err != nil {
				return fail(err)
			}
			defer f.Close()
			in = f
		}
		r, err := review.ReadCauseReport(in)
		if err != nil {
			return fail(err)
		}
		if _, err = fmt.Fprint(out, "Saved report (offline, not re-executed)\n", r.Text()); err != nil {
			return fail(err)
		}
		return 0
	case "analyze", "minimize":
	default:
		return fail(errors.New(causeUsage))
	}
	o := review.CauseOptions{Minimize: args[0] == "minimize"}
	f := pflag.NewFlagSet("pigo cause "+args[0], pflag.ContinueOnError)
	f.SetOutput(diag)
	f.Usage = func() { fmt.Fprintln(diag, causeUsage); f.PrintDefaults() }
	var asJSON bool
	var patch, contract, report string
	cmd.project(f, &o.Cwd)
	f.StringVar(&contract, "contract", "", "additional reviewed behavior contract, relative to -C")
	f.StringArrayVar(&o.Files, "file", nil, "test only changes to this implementation path (relative to -C, repeatable)")
	f.StringVar(&o.Granularity, "granularity", "hunk", "group edits by file, hunk or line")
	f.IntVar(&o.MaxRuns, "max-runs", 48, "snapshot execution budget including controls and confirmations (5–512)")
	f.DurationVar(&o.Timeout, "timeout", 5*time.Minute, "total wall time budget")
	f.BoolVar(&o.Approve, "approve", false, "trust selected revisions, intermediate source and base checks for this run")
	f.BoolVar(&o.Deep, "deep", false, "include deep checks")
	f.StringVar(&report, "report", "", "also write JSON evidence to a new file relative to -C")
	f.BoolVar(&asJSON, "json", false, "write a versioned cause report including trial evidence")
	if o.Minimize {
		f.StringVar(&patch, "out", "", "create a new confirmed patch relative to -C, never apply it")
	}
	if err := cmd.parse(f, args[1:]); errors.Is(err, pflag.ErrHelp) {
		return 0
	} else if err != nil {
		return fail(err)
	}
	if f.NArg() > 2 || o.Timeout <= 0 || o.MaxRuns < 5 || o.MaxRuns > 512 || o.Granularity == "" || f.Changed("contract") && contract == "" || f.Changed("out") && patch == "" || f.Changed("report") && report == "" {
		return fail(errors.New(causeUsage))
	}
	for _, ref := range f.Args() {
		if strings.TrimSpace(ref) == "" || strings.HasPrefix(ref, "-") {
			return fail(fmt.Errorf("invalid Git reference %q", ref))
		}
	}
	o.Base, o.Target = f.Arg(0), f.Arg(1)
	cwd, err := filepath.Abs(o.Cwd)
	if err != nil {
		return fail(err)
	}
	o.Cwd, err = filepath.EvalSymlinks(cwd)
	if err != nil {
		return fail(err)
	}
	if !o.Approve && !cmd.trusted(o.Cwd) {
		return fail(fmt.Errorf("untrusted project: review all revisions and intermediate checks before using --approve"))
	}
	resolve := func(path string) string {
		if filepath.IsAbs(path) {
			return path
		}
		return filepath.Join(o.Cwd, path)
	}
	if report != "" && patch != "" && filepath.Clean(resolve(report)) == filepath.Clean(resolve(patch)) {
		return fail(fmt.Errorf("patch and report require distinct paths"))
	}
	if contract != "" {
		o.Contract, err = loadContract(resolve(contract))
		if err != nil {
			return fail(err)
		}
	}
	r, err := review.AnalyzeCause(ctx, o)
	if err != nil {
		return fail(err)
	}
	if report != "" {
		data, e := json.Marshal(r)
		if e != nil {
			return fail(e)
		}
		if e := writeNewFile(resolve(report), append(data, '\n')); e != nil {
			return fail(e)
		}
	}
	if patch != "" && r.Verdict == "minimal" && len(r.Patch) > 0 {
		if err = writeNewFile(resolve(patch), r.Patch); err != nil {
			return fail(err)
		}
	}
	if asJSON {
		err = json.NewEncoder(out).Encode(r)
	} else {
		_, err = io.WriteString(out, r.Text())
	}
	if err != nil {
		return fail(err)
	}
	if r.Verdict != "analyzed" && r.Verdict != "minimal" {
		return 1
	}
	return 0
}
