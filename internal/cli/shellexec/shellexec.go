// Package shellexec runs a user's shell command for the interactive "!cmd"
// escape shared by the REPL and the TUI. It exists so both front-ends execute a
// line the same way the bash tool does — the user's shell, a dedicated process
// group, and no LLM round-trip — while keeping the output separate from the
// conversation model.
package shellexec

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
)

// Result is the outcome of a shell escape. ExitCode is the command's exit status
// (-1 when it never started); Err is non-nil only when the command could not be
// launched or the context was cancelled. A non-zero exit with a nil Err is a
// normal result the caller renders, not a failure.
type Result struct {
	ExitCode int
	Err      error
}

// Run executes command through the user's shell with dir as the working
// directory, streaming combined stdout and stderr to out. stdin is left
// unattached so a command that reads from the terminal cannot steal the
// interactive reader, mirroring the bash tool's non-interactive contract.
func Run(ctx context.Context, dir, command string, out io.Writer) Result {
	shell, flag := resolveShell(runtime.GOOS, exec.LookPath)
	cmd := exec.CommandContext(ctx, shell, flag, command)
	configureProcessGroup(cmd)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Stdout = out
	cmd.Stderr = out
	err := cmd.Run()
	if ctxErr := ctx.Err(); ctxErr != nil {
		// Cancellation (Ctrl-C) tears the process group down; surface it as the
		// reason rather than a misleading exit code.
		return Result{ExitCode: -1, Err: ctxErr}
	}
	if err == nil {
		return Result{}
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return Result{ExitCode: ee.ExitCode()}
	}
	return Result{ExitCode: -1, Err: err}
}

// resolveShell picks the interpreter and the flag that makes it read the command
// string from the next argument. On Unix it honors $SHELL first so the user's
// aliases and functions apply, then falls back to bash and sh. On Windows it
// mirrors the bash tool: prefer a real bash (Git Bash / WSL / MSYS), then
// PowerShell, then cmd, so a command still runs on a stock machine. lookPath is
// injectable for tests.
func resolveShell(goos string, lookPath func(string) (string, error)) (shell, flag string) {
	if goos == "windows" {
		if p, err := lookPath("bash"); err == nil {
			return p, "-c"
		}
		if p, err := lookPath("powershell"); err == nil {
			return p, "-Command"
		}
		return "cmd", "/C"
	}
	if sh := os.Getenv("SHELL"); sh != "" {
		return sh, "-c"
	}
	if p, err := lookPath("bash"); err == nil {
		return p, "-c"
	}
	return "sh", "-c"
}
