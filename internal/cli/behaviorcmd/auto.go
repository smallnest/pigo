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

	"github.com/smallnest/pigo/internal/cli/run"
	"github.com/smallnest/pigo/internal/review"
	"github.com/spf13/pflag"
)

const autoUsage = `Usage: pigo auto plan|run|resume --task TEXT [flags]
       pigo auto history [-C DIR] [--json | --clear]
Default input is the working tree. --candidate REF selects a commit, repeat for competition.
Agents receive only selected files from BASE and the task, and require --allow-generated.
Only execute trusted code. Worktrees do not isolate the host or network.
Exit 0 for planned/satisfied, 1 for unresolved checks, 2 for usage/execution errors.`

func RunAuto(args []string, out, diag io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return invocation{}.auto(ctx, args, out, diag)
}

func (cmd invocation) auto(ctx context.Context, args []string, out, diag io.Writer) int {
	fail := func(e error) int { fmt.Fprintln(diag, e); return 2 }
	if len(args) == 0 {
		return fail(errors.New(autoUsage))
	}
	var o review.AutoOptions
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Fprintln(out, autoUsage)
		return 0
	case "plan":
		o.PlanOnly = true
	case "resume":
		o.Resume = true
	case "run", "history":
	default:
		return fail(errors.New(autoUsage))
	}
	f := pflag.NewFlagSet("pigo auto "+args[0], pflag.ContinueOnError)
	f.SetOutput(diag)
	f.Usage = func() { fmt.Fprintln(diag, autoUsage); f.PrintDefaults() }
	var asJSON, clear bool
	var contract, patch, report string
	var agents []string
	cmd.project(f, &o.Cwd)
	f.BoolVar(&asJSON, "json", false, "emit JSON evidence")
	if args[0] == "history" {
		f.BoolVar(&clear, "clear", false, "forget scheduling outcomes for this project directory")
	} else {
		f.StringVar(&o.Task, "task", "", "task description")
		f.StringVar(&o.Base, "base", "HEAD", "frozen Git baseline")
		f.StringArrayVar(&o.Refs, "candidate", nil, "Git implementation revision (repeatable)")
		f.StringArrayVar(&o.Files, "file", nil, "selected source relative to -C (repeatable)")
		f.StringArrayVar(&agents, "agent", nil, "authorized development connection (repeatable)")
		f.BoolVar(&o.AllowGenerated, "allow-generated", false, "send selected source and run generated changes")
		f.BoolVar(&o.Approve, "approve", false, "trust selected revisions, base checks and intermediate code for this run")
		f.BoolVar(&o.Deep, "deep", false, "require deep checks even at low risk")
		f.BoolVar(&o.Repair, "repair", false, "require a reproducible failure on the baseline")
		f.BoolVar(&o.Learn, "learn", true, "use and record local project outcomes")
		f.StringVar(&o.Granularity, "granularity", "hunk", "file, hunk or line")
		f.StringVar(&contract, "contract", "", "additional reviewed acceptance contract")
		f.DurationVar(&o.Timeout, "timeout", 5*time.Minute, "wall time for this invocation")
		f.IntVar(&o.MaxRuns, "max-runs", 48, "upper bound on verification snapshots after selection (5–512)")
		f.IntVar(&o.MaxTokens, "max-tokens", 8192, "total requested output token ceiling")
		f.Float64Var(&o.OutputPrice, "output-price", 0, "USD per 1000 output tokens, excluding input and other fees")
		f.Float64Var(&o.CostLimit, "max-output-usd", 0, "output cost ceiling at supplied price (0 disables)")
		if !o.PlanOnly {
			f.StringVar(&o.Checkpoint, "checkpoint", "", "private checkpoint name (stores generated source when applicable)")
			f.StringVar(&patch, "out", "", "create verified patch, never apply")
			f.StringVar(&report, "report", "", "create full JSON report")
		}
	}
	if err := cmd.parse(f, args[1:]); errors.Is(err, pflag.ErrHelp) {
		return 0
	} else if err != nil {
		return fail(err)
	}
	if cmd.readOnly && clear {
		return fail(errors.New("Read-only plan mode: cannot clear project history."))
	}
	if cmd.dir != "" && args[0] != "history" && !f.Changed("task") && f.NArg() > 0 {
		o.Task = strings.Join(f.Args(), " ")
	} else if f.NArg() != 0 {
		return fail(errors.New(autoUsage))
	}
	if cmd.dir != "" && args[0] != "history" && strings.TrimSpace(o.Task) == "" {
		return fail(errors.New(cmd.usage))
	}
	if f.Changed("contract") && contract == "" || f.Changed("report") && report == "" || f.Changed("out") && patch == "" || f.Changed("checkpoint") && o.Checkpoint == "" {
		return fail(errors.New(autoUsage))
	}
	dir, err := filepath.Abs(o.Cwd)
	if err != nil {
		return fail(err)
	}
	o.Cwd, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return fail(err)
	}
	if args[0] == "history" {
		rows, err := review.Experiences(o.Cwd, clear)
		if err != nil {
			return fail(err)
		}
		if asJSON {
			if e := json.NewEncoder(out).Encode(rows); e != nil {
				return fail(e)
			}
		} else {
			fmt.Fprintf(out, "%d project outcomes\n", len(rows))
			for _, row := range rows {
				fmt.Fprintf(out, "%.12s %s %q %q %q removed=%d exhausted=%t\n", row.ID, row.At.Format(time.RFC3339), row.Category, row.Strategy, row.Verdict, row.Removed, row.Exhausted)
			}
		}
		return 0
	}
	if !o.PlanOnly && !o.Approve && !cmd.trusted(o.Cwd) {
		return fail(errors.New("untrusted project; review code before using --approve"))
	}
	for _, ref := range append([]string{o.Base}, o.Refs...) {
		if strings.TrimSpace(ref) == "" || strings.HasPrefix(ref, "-") {
			return fail(errors.New("invalid Git reference"))
		}
	}
	resolve := func(path string) string {
		if filepath.IsAbs(path) {
			return filepath.Clean(path)
		}
		return filepath.Join(o.Cwd, path)
	}
	if patch != "" && report != "" && resolve(patch) == resolve(report) {
		return fail(errors.New("distinct patch and report paths required"))
	}
	if contract != "" {
		o.Contract, err = loadContract(resolve(contract))
		if err != nil {
			return fail(err)
		}
	}
	for _, name := range agents {
		if strings.TrimSpace(name) == "" {
			return fail(errors.New("expected a named agent"))
		}
		o.Agents = append(o.Agents, review.Implementer{Connection: name, Generate: run.DevelopmentAgent(name)})
	}
	r, err := review.Auto(ctx, o)
	if err != nil {
		return fail(err)
	}
	if report != "" {
		data, e := json.Marshal(r)
		if e != nil {
			return fail(e)
		}
		if e = writeNewFile(resolve(report), append(data, '\n')); e != nil {
			return fail(e)
		}
	}
	if patch != "" && r.Verdict == "satisfied" {
		if len(r.Patch) == 0 {
			return fail(errors.New("missing verified patch"))
		}
		if e := writeNewFile(resolve(patch), r.Patch); e != nil {
			return fail(e)
		}
	}
	if asJSON {
		err = json.NewEncoder(out).Encode(r)
	} else {
		_, err = io.WriteString(out, r.Text())
		if cmd.dir != "" && patch != "" && r.Verdict == "satisfied" && err == nil {
			_, err = fmt.Fprintf(out, "Saved patch: %s (not applied)\n", patch)
		}
	}
	if err != nil {
		return fail(err)
	}
	if r.Verdict == "satisfied" || r.Verdict == "planned" {
		return 0
	}
	return 1
}
