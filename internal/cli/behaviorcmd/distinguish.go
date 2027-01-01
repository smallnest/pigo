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

	"github.com/smallnest/pigo/internal/cli/run"
	"github.com/smallnest/pigo/internal/review"
)

func challengeFlags(f *pflag.FlagSet, o *review.ChallengeOptions) {
	f.StringVar(&o.Target, "target", "", "relative FILE:FUNCTION (default first shared scalar target in changed sources)")
	f.StringVar(&o.Property, "property", "", "approved unary property abs, clamp-zero or identity (requires --target)")
	f.IntVar(&o.MaxInputs, "max-inputs", 48, "input limit per discovery or shrink batch (4–256)")
}

func distinguish(args []string, out, diag io.Writer) int {
	var b review.BehaviorOptions
	var o review.ChallengeOptions
	var contract, output, from string
	var asJSON bool
	f := pflag.NewFlagSet("pigo behavior distinguish", pflag.ContinueOnError)
	f.SetOutput(diag)
	f.Usage = func() {
		fmt.Fprintln(diag, "Usage: pigo behavior distinguish LEFT RIGHT [flags]\nRun only on trusted deterministic side-effect-free functions. Exit 0 means no difference found in sampled inputs, 1 means different, violated or unknown, 2 means error.")
		f.PrintDefaults()
	}
	challengeFlags(f, &o)
	f.StringVarP(&b.Cwd, "cwd", "C", ".", "project directory")
	f.DurationVar(&b.Timeout, "timeout", 2*time.Minute, "total budget")
	f.BoolVar(&b.Approve, "approve", false, "trust these Git revisions for this invocation")
	f.BoolVar(&asJSON, "json", false, "write JSON observations and evidence")
	f.StringVar(&contract, "contract", "", "live function cases used as seeds and exact expectations")
	f.StringVar(&output, "out", "", "create a contract draft for a confirmed counterexample")
	f.StringVar(&from, "expect-from", "", "explicitly use left or right as the reference for a draft when no other oracle exists")
	if err := f.Parse(args); errors.Is(err, pflag.ErrHelp) {
		return 0
	} else if err != nil {
		fmt.Fprintln(diag, err)
		return 2
	}
	fail := func(err error) int {
		if asJSON {
			_ = json.NewEncoder(out).Encode(map[string]any{"version": 1, "verdict": "unknown", "error": err.Error()})
		} else {
			fmt.Fprintln(diag, err)
		}
		return 2
	}
	if f.NArg() != 2 || b.Timeout <= 0 || o.MaxInputs < 4 || f.Changed("out") && output == "" || f.Changed("contract") && contract == "" || from != "" && (output == "" || from != "left" && from != "right" || o.Property != "" || contract != "") {
		return fail(fmt.Errorf("invalid references, limits or draft options"))
	}
	b.Base, b.Target = f.Arg(0), f.Arg(1)
	cwd, err := filepath.Abs(b.Cwd)
	if err != nil {
		return fail(err)
	}
	b.Cwd, err = filepath.EvalSymlinks(cwd)
	if err != nil {
		return fail(err)
	}
	if !b.Approve && !run.Trusted(b.Cwd) {
		return fail(fmt.Errorf("untrusted project: review both revisions and use --approve"))
	}
	resolve := func(path string) string {
		if filepath.IsAbs(path) {
			return path
		}
		return filepath.Join(b.Cwd, path)
	}
	if contract != "" {
		b.Contract, err = loadContract(resolve(contract))
		if err != nil {
			return fail(err)
		}
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	r, err := review.Distinguish(ctx, b, o)
	if err != nil {
		return fail(err)
	}
	if from != "" && r.Verdict == "different" {
		path, name, _ := strings.Cut(r.Target, ":")
		r.Draft = &review.BehaviorContract{Version: 1, Cases: []review.BehaviorCase{{Path: path, Function: name, Args: r.Arguments, Expected: r.Results[from]}}}
	}
	if output != "" && r.Draft != nil {
		if err := writeNewContract(resolve(output), r.Draft); err != nil {
			return fail(err)
		}
	}
	if asJSON {
		err = json.NewEncoder(out).Encode(r)
	} else {
		_, err = io.WriteString(out, r.Text())
	}
	if err != nil {
		fmt.Fprintln(diag, err)
		return 2
	}
	if r.Verdict != "no_difference" {
		return 1
	}
	return 0
}
