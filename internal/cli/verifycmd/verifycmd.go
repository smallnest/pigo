// Package verifycmd runs the verification engine without an implementation session.
package verifycmd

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
	"github.com/smallnest/pigo/internal/verification"
)

func Run(args []string, out, errOut io.Writer) int {
	fs := pflag.NewFlagSet("pigo verify", pflag.ContinueOnError)
	fs.SetOutput(errOut)
	var opts review.VerifyOptions
	var asJSON, strict bool
	var connection string
	fs.StringVar(&connection, "agent", "", "with --deep, send task and source excerpts to this named connection for independent tests")
	fs.StringVarP(&opts.Cwd, "cwd", "C", ".", "project directory")
	fs.StringVar(&opts.Base, "base", "", "only check changes since this Git commit, including local edits")
	fs.StringArrayVar(&opts.Requirements, "require", nil, "acceptance item, e.g. 'refund once => TestRefund' (repeatable)")
	fs.BoolVar(&opts.Regression, "regression", false, "require failing-before/passing-after evidence against --base (default HEAD)")
	fs.BoolVar(&opts.Deep, "deep", false, "include deep checks")
	fs.BoolVar(&asJSON, "json", false, "write a versioned verification report to stdout")
	fs.BoolVar(&strict, "strict", false, "also fail on unknown or missing evidence")
	fs.DurationVar(&opts.Timeout, "timeout", 2*time.Minute, "overall verification budget")
	fs.BoolVar(&opts.ApproveConfig, "approve", false, "trust this project and its checks for this invocation only")
	fs.BoolVar(&opts.RememberConfig, "trust-config", false, "remember approval of this exact .pigo/verify.toml in a trusted project")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: pigo verify [flags]\nRun project checks in a temporary Git worktree, without a model unless --deep --agent CONNECTION is given.\nExit 0: no blocking findings, 1: failed checks (also unknown with --strict), 2: usage or setup error.")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); errors.Is(err, pflag.ErrHelp) {
		return 0
	} else if err != nil {
		fmt.Fprintln(errOut, err)
		return 2
	}
	connection = strings.TrimSpace(connection)
	invalidAgent := fs.Changed("agent") && (!opts.Deep || connection == "" || strings.HasPrefix(connection, "-"))
	if invalidAgent || fs.NArg() != 0 || opts.Timeout <= 0 || fs.Changed("base") && opts.Base == "" {
		fs.Usage()
		return 2
	}
	for _, r := range opts.Requirements {
		if strings.TrimSpace(r) == "" {
			fmt.Fprintln(errOut, "--require cannot be blank")
			return 2
		}
	}
	cwd, err := filepath.Abs(opts.Cwd)
	if err == nil {
		cwd, err = filepath.EvalSymlinks(cwd)
	}
	if err == nil && !opts.ApproveConfig && !run.Trusted(cwd) {
		err = fmt.Errorf("untrusted project: review the project and use --approve for a single run")
	}
	var r *review.GateOutcome
	if err != nil {
		r = &review.GateOutcome{Version: 1, Verdict: "unknown", ExecutionError: true, Summary: err.Error(), Report: err.Error(), Checks: []verification.Evidence{}}
	} else {
		opts.Cwd = cwd
		opts.Reviewer = run.IndependentReviewer(connection)
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
		defer cancel()
		r = review.VerifyWorkspace(ctx, opts)
	}
	if asJSON {
		err = json.NewEncoder(out).Encode(r)
	} else {
		_, err = fmt.Fprintln(out, r.Report)
	}
	if err != nil {
		fmt.Fprintln(errOut, err)
		return 2
	}
	if r.ExecutionError {
		return 2
	}
	if r.Verdict == "violated" || strict && !r.Passed {
		return 1
	}
	return 0
}
