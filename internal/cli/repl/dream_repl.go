// This file implements the manual `/dream` REPL command (SPEC §4.1, US-007):
// it delegates subprocess execution, lock checks, argument parsing, and
// status/report rendering to internal/cli/dreamcmd while preserving the REPL's
// package-level seams (spawnDream, dreamRunTimeout, RenderReportTable,
// RenderReportLine) for existing callers and unit tests.
package repl

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/smallnest/pigo/internal/cli/dreamcmd"
	"github.com/smallnest/pigo/internal/cli/ui"
	"github.com/smallnest/pigo/internal/dream"
)

// dreamSubprocessResult is the parsed outcome of one spawn: the decoded Report
// plus whatever the child wrote to stderr.
type dreamSubprocessResult struct {
	report dream.Report
	stderr string
}

// spawnDream is the seam that launches the dream subprocess and decodes its
// stdout Report. It is a package var so tests can substitute a canned stdout.
var spawnDream = spawnDreamSubprocess

func spawnDreamSubprocess(ctx context.Context, projectDir string, dryRun bool) (dreamSubprocessResult, error) {
	res, err := dreamcmd.SpawnSubprocess(ctx, projectDir, dryRun)
	return dreamSubprocessResult{report: res.Report, stderr: res.Stderr}, err
}

// runDream handles an intercepted `/dream` (bare, `--dry-run`, or `status`) line.
func runDream(out io.Writer, deps replDeps, line string) {
	if dreamcmd.IsStatusCommand(line) {
		root := deps.memoryRoot
		if root == "" {
			root = dream.ResolveMemoryRoot()
		}
		dreamcmd.RenderStatus(out, root, deps.dreamCfg, time.Now())
		return
	}

	dryRun := dreamHasDryRun(line)

	if dreamLockHeld(deps.memoryRoot) {
		fmt.Fprintln(out, ui.Colorize(ui.Enabled(), ui.Yellow, "已有 dream 在运行 (a dream consolidation is already running)"))
		return
	}

	progress := "Dreaming… (consolidating memory)"
	if dryRun {
		progress = "Dreaming… (dry-run, analyzing memory — nothing will be written)"
	}
	fmt.Fprintln(out, ui.Colorize(ui.Enabled(), ui.Dim, progress))

	ctx, cancel := context.WithTimeout(context.Background(), dreamRunTimeout)
	defer cancel()
	res, err := spawnDream(ctx, deps.cwd, dryRun)
	if err != nil {
		fmt.Fprintf(out, "%s %v\n", ui.Colorize(ui.Enabled(), ui.Red, "dream failed:"), err)
		return
	}
	RenderReportTable(out, res.report)
}

// dreamRunTimeout bounds a manual /dream subprocess (SPEC §6.3 default 10min).
var dreamRunTimeout = dreamcmd.RunTimeout

func dreamHasDryRun(line string) bool {
	return dreamcmd.HasDryRun(line)
}

func dreamLockHeld(memoryRoot string) bool {
	return dreamcmd.LockHeld(memoryRoot)
}

// RenderReportTable writes the full change report.
func RenderReportTable(out io.Writer, r dream.Report) {
	dreamcmd.RenderReportTable(out, r)
}

// RenderReportLine renders a compact one-line summary of a dream Report.
func RenderReportLine(r dream.Report) string {
	return dreamcmd.RenderReportLine(r)
}
