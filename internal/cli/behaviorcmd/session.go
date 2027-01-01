package behaviorcmd

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"slices"

	"github.com/smallnest/pigo/internal/cli/run"
	"github.com/spf13/pflag"
)

// An interactive command is bound to the directory whose trust the host checked.
// The standalone CLI instead accepts -C and checks persistent trust.
type invocation struct {
	dir      string
	usage    string
	readOnly bool
}

func (cmd invocation) project(f *pflag.FlagSet, cwd *string) {
	if cmd.dir != "" {
		*cwd = cmd.dir
		return
	}
	f.StringVarP(cwd, "cwd", "C", ".", "project directory")
}

func (cmd invocation) trusted(dir string) bool {
	if cmd.dir != "" {
		return dir == cmd.dir
	}
	return run.Trusted(dir)
}

func (cmd invocation) parse(f *pflag.FlagSet, args []string) error {
	if cmd.dir != "" {
		f.Usage = func() { fmt.Fprintln(f.Output(), cmd.usage); f.PrintDefaults() }
	}
	if err := f.Parse(args); err != nil || cmd.dir == "" {
		return err
	}
	// Reports and contracts are relative to the session, including through symlinks.
	for _, flag := range []string{"contract", "out", "draft", "patch-dir", "report", "pairs"} {
		if !f.Changed(flag) {
			continue
		}
		path, err := f.GetString(flag)
		if err != nil || !filepath.IsLocal(path) {
			return fmt.Errorf("--%s requires a project-relative path", flag)
		}
		parent := filepath.Dir(path)
		if flag == "pairs" || flag == "contract" {
			parent = path
		}
		resolved, err := filepath.EvalSymlinks(filepath.Join(cmd.dir, parent))
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(cmd.dir, resolved)
		if err != nil || !filepath.IsLocal(rel) {
			return fmt.Errorf("--%s must stay in the project", flag)
		}
	}
	return nil
}

var sessionUsage = map[string]string{
	"/auto":     "/auto plan|run|resume TASK [--base REF] [--candidate REF ...] [--file PATH] [flags]\n/auto history [--clear]\nDefault: HEAD vs working tree. Plan runs no tests. Run can export a new patch with --out. --allow-generated permits sending selected source to agents.\nExample: /auto run 'fix price' --base base --candidate fix --candidate free --contract cases.json --out repair.patch",
	"/behavior": "/behavior diff|distinguish|bisect|shrink BASE TARGET [flags]\n/behavior compete BASE REF_A REF_B [flags]",
	"/cause":    "/cause analyze|minimize [BASE [TARGET]] [flags]\nOmit TARGET for working changes. Minimize can export a new patch with --out.",
	"/bench":    "/bench --count N [--ref REF] [flags]  Replay Go history without models.\n/bench --pairs FILE  Summarize paired observations offline.",
}

// Session runs the same handlers as the CLI without a shell, process-wide
// signal handlers, stdin prompts or changes to the process working directory.
func Session(ctx context.Context, dir, name string, args []string, allowed, readOnly bool, out io.Writer) {
	usage := sessionUsage[name]
	help := func() {
		fmt.Fprintln(out, usage)
		fmt.Fprintln(out, "Run only trusted code. Paths are relative to this session. Use --help after the action for flags.")
	}
	if len(args) == 0 || slices.Contains([]string{"help", "-h", "--help"}, args[0]) {
		help()
		return
	}
	if !allowed || dir == "" {
		fmt.Fprintln(out, "Trusted project and allowed bash tool required.")
		return
	}
	if readOnly && (name != "/auto" || args[0] != "plan" && args[0] != "history") {
		fmt.Fprintln(out, "Read-only plan mode: use /auto plan TASK or /auto history.")
		return
	}
	if err := ctx.Err(); err != nil {
		fmt.Fprintln(out, err)
		return
	}
	root, err := filepath.Abs(dir)
	if err == nil {
		root, err = filepath.EvalSymlinks(root)
	}
	if err != nil {
		fmt.Fprintln(out, err)
		return
	}
	cmd := invocation{dir: root, usage: usage, readOnly: readOnly}
	switch name {
	case "/auto":
		if !slices.Contains([]string{"plan", "run", "resume", "history"}, args[0]) {
			help()
			return
		}
		cmd.auto(ctx, args, out, out)
	case "/behavior":
		if !slices.Contains([]string{"diff", "distinguish", "bisect", "shrink", "compete"}, args[0]) {
			help()
			return
		}
		cmd.behavior(ctx, args, nil, out, out)
	case "/cause":
		if args[0] != "analyze" && args[0] != "minimize" {
			help()
			return
		}
		cmd.cause(ctx, args, nil, out, out)
	case "/bench":
		cmd.bench(ctx, args, out, out)
	}
}
