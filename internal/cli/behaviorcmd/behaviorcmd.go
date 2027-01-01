// Package behaviorcmd compares committed behaviors and isolated implementations.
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

const usage = `Usage: pigo behavior diff BASE TARGET [flags]
       pigo behavior distinguish LEFT RIGHT [--target FILE:FUNCTION] [--property NAME] [--out FILE]
       pigo behavior compete BASE [REF ...] [--model CONNECTION ...] [flags]
       pigo behavior bisect BASE TARGET [--contract FILE] [--max-steps N] [--shrink]
       pigo behavior shrink BASE TARGET --contract FILE [--max-runs N] [--out FILE]
       pigo behavior capture REPORT.json > cases.json
       pigo behavior contract list|diff|evolve|deprecate|retire ...

Compare two trusted Git commits with the base revision's checks or a reviewed contract.
Capture writes a draft from pigo verify --json (named observations or independent cases). Use - for stdin.
Compete requires a unique winner for exit 0. See pigo behavior compete --help.
Diff exit 0: no violations, 1: violation (also unknown with --strict), 2: usage or execution error.`

func Run(args []string, in io.Reader, out, diag io.Writer) int {
	if len(args) > 0 && (args[0] == "capture" || args[0] == "contract") {
		return invocation{}.behavior(context.Background(), args, in, out, diag)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return invocation{}.behavior(ctx, args, in, out, diag)
}

func (cmd invocation) behavior(ctx context.Context, args []string, in io.Reader, out, diag io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(diag, usage)
		return 2
	}
	switch args[0] {
	case "--help", "-h", "help":
		fmt.Fprintln(out, usage)
		return 0
	case "distinguish":
		return cmd.distinguish(ctx, args[1:], out, diag)
	case "compete":
		return cmd.compete(ctx, args[1:], out, diag)
	case "contract":
		return contractCommand(args[1:], out, diag)
	case "capture":
		if len(args) != 2 {
			fmt.Fprintln(diag, usage)
			return 2
		}
		if args[1] == "-h" || args[1] == "--help" {
			fmt.Fprintln(out, usage)
			return 0
		}
		if args[1] != "-" {
			f, err := os.Open(args[1])
			if err != nil {
				fmt.Fprintln(diag, err)
				return 2
			}
			defer f.Close()
			in = f
		}
		c, err := review.CaptureBehavior(in)
		if err != nil {
			fmt.Fprintln(diag, err)
			return 2
		}
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(c); err != nil {
			fmt.Fprintln(diag, err)
			return 2
		}
		return 0
	case "diff", "bisect", "shrink":
		return cmd.compare(ctx, args[0], args[1:], out, diag)
	default:
		fmt.Fprintln(diag, usage)
		return 2
	}
}

func (cmd invocation) compare(ctx context.Context, action string, args []string, out, diag io.Writer) int {
	fs := pflag.NewFlagSet("pigo behavior "+action, pflag.ContinueOnError)
	fs.SetOutput(diag)
	var opts review.BehaviorOptions
	var strict, asJSON bool
	var contract string
	var maxSteps, maxRuns int
	var shrink bool
	var output string
	if action == "bisect" {
		fs.BoolVar(&shrink, "shrink", false, "also minimize the first regression (requires --contract)")
		fs.IntVar(&maxSteps, "max-steps", 64, "maximum revisions to compare against BASE (including TARGET)")
	}
	if action != "diff" {
		fs.IntVar(&maxRuns, "max-runs", 48, "shrink comparison budget, including confirmation")
		fs.StringVar(&output, "out", "", "write a confirmed reproducer to a new file relative to -C")
	}
	cmd.project(fs, &opts.Cwd)
	fs.StringVar(&opts.Rule, "rule", "", "select a live rule ID from --contract")
	fs.StringVar(&contract, "contract", "", "run only the cases in this reviewed JSON file (relative to -C)")
	fs.BoolVar(&opts.Approve, "approve", false, "trust all selected revisions and base checks for this invocation")
	fs.BoolVar(&opts.Deep, "deep", false, "include deep project checks")
	fs.BoolVar(&strict, "strict", false, "also reject unresolved differences and missing evidence")
	fs.BoolVar(&asJSON, "json", false, "write a versioned JSON report")
	fs.DurationVar(&opts.Timeout, "timeout", 2*time.Minute, "total comparison budget")
	fs.Usage = func() { fmt.Fprintln(diag, usage); fs.PrintDefaults() }
	if err := cmd.parse(fs, args); errors.Is(err, pflag.ErrHelp) {
		return 0
	} else if err != nil {
		fmt.Fprintln(diag, err)
		return 2
	}
	if fs.Changed("rule") && (opts.Rule == "" || contract == "") {
		fs.Usage()
		return 2
	}
	reducing := action == "shrink" || shrink
	if reducing && (maxRuns < 2 || contract == "") || !reducing && (fs.Changed("max-runs") || fs.Changed("out")) || fs.Changed("out") && output == "" {
		fs.Usage()
		return 2
	}
	if action == "bisect" && maxSteps < 1 || fs.NArg() != 2 || opts.Timeout <= 0 || fs.Changed("contract") && (contract == "" || opts.Deep) {
		fs.Usage()
		return 2
	}
	opts.Base, opts.Target = fs.Arg(0), fs.Arg(1)
	for _, ref := range fs.Args() {
		if strings.TrimSpace(ref) == "" || strings.HasPrefix(ref, "-") {
			fs.Usage()
			return 2
		}
	}
	fail := func(err error) int {
		if asJSON {
			_ = json.NewEncoder(out).Encode(review.BehaviorReport{Version: 1, Verdict: "unknown", Summary: err.Error()})
		} else {
			fmt.Fprintln(diag, err)
		}
		return 2
	}
	cwd, err := filepath.Abs(opts.Cwd)
	if err != nil {
		return fail(err)
	}
	opts.Cwd, err = filepath.EvalSymlinks(cwd)
	if err != nil {
		return fail(err)
	}
	if !opts.Approve && !cmd.trusted(opts.Cwd) {
		return fail(fmt.Errorf("untrusted project: review all selected revisions and use --approve for this run"))
	}
	if contract != "" {
		if !filepath.IsAbs(contract) {
			contract = filepath.Join(opts.Cwd, contract)
		}
		opts.Contract, err = loadContract(contract)
		if err != nil {
			return fail(err)
		}
	}
	ctx, stop := context.WithTimeout(ctx, opts.Timeout)
	defer stop()
	var minimized *review.BehaviorContract
	var report interface{ Text() string }
	var verdict string
	switch action {
	case "bisect":
		r, err := review.BisectBehavior(ctx, opts, maxSteps)
		if err != nil {
			return fail(err)
		}
		if shrink {
			if err := r.Shrink(ctx, opts, maxRuns); err != nil {
				return fail(err)
			}
			if r.Reproducer != nil {
				minimized = r.Reproducer.Minimized
			}
		}
		report, verdict = r, r.Verdict
	case "shrink":
		r, err := review.ShrinkBehavior(ctx, opts, maxRuns)
		if err != nil {
			return fail(err)
		}
		report, verdict, minimized = r, r.Verdict, r.Minimized
	default:
		r, err := review.DiffBehavior(ctx, opts)
		if err != nil {
			return fail(err)
		}
		report, verdict = r, r.Verdict
	}
	if output != "" && minimized != nil {
		if !filepath.IsAbs(output) {
			output = filepath.Join(opts.Cwd, output)
		}
		if err := writeNewContract(output, minimized); err != nil {
			return fail(err)
		}
	}
	if asJSON {
		err = json.NewEncoder(out).Encode(report)
	} else {
		_, err = io.WriteString(out, report.Text())
	}
	if err != nil {
		fmt.Fprintln(diag, err)
		return 2
	}
	if verdict == "violated" || strict && verdict != "satisfied" {
		return 1
	}
	return 0
}

func writeNewContract(path string, c *review.BehaviorContract) error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeNewFile(path, append(data, '\n'))
}

func writeNewFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}
