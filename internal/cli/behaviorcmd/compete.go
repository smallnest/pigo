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
	"strconv"
	"strings"
	"time"

	"github.com/spf13/pflag"

	"github.com/smallnest/pigo/internal/cli/run"
	"github.com/smallnest/pigo/internal/review"
)

const competeUsage = `Usage: pigo behavior compete BASE REF_A REF_B [flags]
       pigo behavior compete BASE [REF ...] --model NAME [--model NAME ...] --task TEXT --file PATH --allow-generated

       pigo behavior compete BASE --adaptive --agent NAME --task TEXT --file PATH --allow-generated

Compare 2–4 implementations using BASE's checks plus optional reviewed cases.
--model and --agent send selected source. --fuse-model additionally sends candidate variants.
Worktrees isolate files, not host access or the network. Run untrusted code in a disposable sandbox.
Exit 0 for a unique winner, 1 for a tie, unknown or no winner, 2 for errors.`

func compete(args []string, out, diag io.Writer) int {
	var o review.CompetitionOptions
	var contract, output, patchDir string
	var models, agents []string
	var challenge bool
	var query review.ChallengeOptions
	var memory, draft, fusionModel string
	var asJSON bool
	f := pflag.NewFlagSet("pigo behavior compete", pflag.ContinueOnError)
	f.SetOutput(diag)
	f.Usage = func() { fmt.Fprintln(diag, competeUsage); f.PrintDefaults() }
	f.StringArrayVar(&agents, "agent", nil, "named connection for independent multi-turn development (repeatable)")
	f.IntVar(&o.Turns, "turns", 4, "tool turns per agent (1–12)")
	f.BoolVar(&o.Adaptive, "adaptive", false, "select workers by task risk, failures and budget, may reuse a single connection")
	f.StringVar(&fusionModel, "fuse-model", "", "send selected files and parent source variants to a named synthesis connection")
	f.BoolVar(&o.Fuse, "fuse", false, "merge compatible source edits and independently verify the new candidate")
	f.BoolVar(&challenge, "challenge", false, "search for a reproducible scalar counterexample among passing implementations")
	challengeFlags(f, &query)
	f.StringVar(&draft, "draft", "", "create a V3 draft from a confirmed challenge with known expectation")
	f.StringVar(&o.Selection.Prefer, "prefer", "", "break ties by latency, memory, maintenance, dependencies, security or compatibility")
	f.BoolVar(&o.Selection.Pareto, "pareto", false, "retain candidates not dominated on all measured dimensions")
	f.BoolVar(&o.Selection.NoNewDependencies, "no-new-dependencies", false, "disallow detected new imports")
	f.StringVar(&memory, "max-memory", "", "reject measured check peak RSS above N, NKB, NMB, NGB or MiB/GiB")
	f.IntVar(&o.Selection.Samples, "samples", 0, "repeat suite serially 2–100 times (default 3 for runtime metrics)")
	f.StringVarP(&o.Cwd, "cwd", "C", ".", "project directory")
	f.BoolVar(&o.Approve, "approve", false, "trust selected revisions and base checks for this run")
	f.BoolVar(&o.Deep, "deep", false, "include deep project checks")
	f.BoolVar(&asJSON, "json", false, "write versioned evidence and decisions")
	f.StringVar(&contract, "contract", "", "additional reviewed behavior contract (relative to -C)")
	f.DurationVar(&o.Timeout, "timeout", 5*time.Minute, "total wall time including generation and verification")
	f.IntVar(&o.Parallel, "parallel", 2, "maximum concurrent candidates (1–4)")
	f.StringArrayVar(&models, "model", nil, "named user connection for one candidate (repeatable)")
	f.StringVar(&o.Task, "task", "", "task sent to all selected models")
	f.StringArrayVar(&o.Files, "file", nil, "allowed implementation file relative to -C (repeatable, sent to models)")
	f.IntVar(&o.MaxTokens, "max-tokens", 8192, "total requested output token budget split among models")
	f.BoolVar(&o.AllowGenerated, "allow-generated", false, "allow sending selected inputs and executing unreviewed generated code")
	f.StringVar(&output, "out", "", "create a new patch file only for a unique winner")
	f.StringVar(&patchDir, "patch-dir", "", "create a new directory with all admitted patches for manual review")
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
	if f.NArg() < 1 || f.Changed("contract") && contract == "" || f.Changed("out") && output == "" || f.Changed("patch-dir") && patchDir == "" || output != "" && patchDir != "" {
		return fail(fmt.Errorf("expected BASE and at most one nonempty export destination"))
	}
	if challenge {
		o.Challenge = &query
	} else if f.Changed("target") || f.Changed("property") || f.Changed("max-inputs") || f.Changed("draft") {
		return fail(fmt.Errorf("challenge options require --challenge"))
	}
	if f.Changed("draft") && draft == "" || f.Changed("max-inputs") && query.MaxInputs < 4 || f.Changed("samples") && o.Selection.Samples < 2 || f.Changed("turns") && (o.Turns < 1 || len(agents) == 0) {
		return fail(fmt.Errorf("invalid draft, input, sample or agent turn options"))
	}
	if f.Changed("max-memory") {
		n, err := memoryBytes(memory)
		if err != nil {
			return fail(err)
		}
		o.Selection.MaxMemory = n
	}
	for _, ref := range f.Args() {
		if strings.TrimSpace(ref) == "" || strings.HasPrefix(ref, "-") {
			return fail(fmt.Errorf("invalid Git reference"))
		}
	}
	o.Base, o.Refs = f.Arg(0), f.Args()[1:]
	cwd, err := filepath.Abs(o.Cwd)
	if err != nil {
		return fail(err)
	}
	o.Cwd, err = filepath.EvalSymlinks(cwd)
	if err != nil {
		return fail(err)
	}
	if !o.Approve && !run.Trusted(o.Cwd) {
		return fail(fmt.Errorf("untrusted project: review selected revisions and use --approve for this run"))
	}
	resolve := func(path string) string {
		if filepath.IsAbs(path) {
			return path
		}
		return filepath.Join(o.Cwd, path)
	}
	if contract != "" {
		o.Contract, err = loadContract(resolve(contract))
		if err != nil {
			return fail(err)
		}
	}
	if f.Changed("fuse-model") {
		o.FusionModel = &review.Implementer{Connection: fusionModel, Generate: run.ImplementationGenerator(fusionModel)}
	}
	for _, name := range models {
		o.Models = append(o.Models, review.Implementer{Connection: name, Generate: run.ImplementationGenerator(name)})
	}
	for _, name := range agents {
		o.Agents = append(o.Agents, review.Implementer{Connection: name, Generate: run.DevelopmentAgent(name)})
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	r, err := review.Compete(ctx, o)
	if err != nil {
		return fail(err)
	}
	if draft != "" && r.Challenge != nil && r.Challenge.Draft != nil {
		if err := writeNewContract(resolve(draft), r.Challenge.Draft); err != nil {
			return fail(err)
		}
	}
	if patchDir != "" {
		if err := os.Mkdir(resolve(patchDir), 0700); err != nil {
			return fail(err)
		}
	}
	for _, c := range r.Candidates {
		if len(c.Patch) == 0 {
			continue
		}
		if patchDir != "" {
			err = writeNewFile(filepath.Join(resolve(patchDir), c.ID+".patch"), c.Patch)
		} else if output != "" && c.ID == r.Winner {
			err = writeNewFile(resolve(output), c.Patch)
		}
		if err != nil {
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
	if r.Winner == "" {
		return 1
	}
	return 0
}

func memoryBytes(text string) (int64, error) {
	text = strings.ToUpper(strings.TrimSpace(text))
	digits := strings.TrimRight(text, "KMGTIB")
	scale := map[string]int64{"": 1, "B": 1, "KB": 1000, "KIB": 1024, "MB": 1000000, "MIB": 1 << 20, "GB": 1000000000, "GIB": 1 << 30}[text[len(digits):]]
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || n <= 0 || scale == 0 || n > ((1<<63)-1)/scale {
		return 0, fmt.Errorf("invalid memory size %q", text)
	}
	return n * scale, nil
}
