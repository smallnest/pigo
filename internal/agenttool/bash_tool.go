// This file implements the bash tool (US-018): run a shell command, streaming
// stdout/stderr back as tool_execution_update partials, honoring a timeout and
// context cancellation (which kills the child process group). A non-zero exit
// is surfaced as an error (isError) whose message carries the captured output.
package agenttool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/smallnest/pigo/internal/agentcore"
)

// bashDefaultTimeout bounds a command that does not specify one.
const bashDefaultTimeout = 2 * time.Minute

// bashMaxTimeout caps any requested timeout.
const bashMaxTimeout = 10 * time.Minute

// bashMaxOutputBytes caps how many bytes of combined stdout/stderr the bash tool
// returns to the model. A single command can emit megabytes (build logs, a big
// cat), which — unlike the timeout cap — would otherwise flow into context whole
// and blow the window. Output past this size is truncated to a head + tail
// preview (see truncateBashOutput), mirroring search's searchMaxResults/"[truncated
// …]" convention. This is the tool's own inner cap; a later executor-layer budget
// may impose a stricter outer limit.
const bashMaxOutputBytes = 30_000

// truncateBashOutput caps s at bashMaxOutputBytes using the shared
// truncateToBudget idiom (head + "[truncated N bytes]" marker + tail, cut on
// UTF-8 rune boundaries). It is the bash tool's own inner cap; the executor
// layer applies a separate, uniform outer budget afterward.
func truncateBashOutput(s string) string {
	return truncateToBudget(s, bashMaxOutputBytes)
}

// trimUTF8Prefix drops trailing bytes of s that form an incomplete rune, so the
// returned prefix ends on a rune boundary.
func trimUTF8Prefix(s string) string {
	for len(s) > 0 {
		if r, size := utf8.DecodeLastRuneInString(s); r == utf8.RuneError && size <= 1 {
			s = s[:len(s)-1]
			continue
		}
		break
	}
	return s
}

// trimUTF8Suffix drops leading bytes of s that form an incomplete rune, so the
// returned suffix starts on a rune boundary.
func trimUTF8Suffix(s string) string {
	for len(s) > 0 {
		if r, size := utf8.DecodeRuneInString(s); r == utf8.RuneError && size <= 1 {
			s = s[1:]
			continue
		}
		break
	}
	return s
}

// BashTool runs shell commands. Dir bounds the working directory (empty = the
// process CWD). Shell selects the interpreter (empty = "bash -c").
type BashTool struct {
	// Dir is the working directory for commands. Empty uses the process CWD.
	Dir string
	// Shell is the interpreter path. Empty defaults to "bash".
	Shell string
	// Jobs holds background jobs launched with run_in_background. When nil,
	// run_in_background is rejected (the front-end did not wire a store).
	Jobs *BashJobStore
	// Snap optionally records git shadow-index snapshots around foreground
	// commands so /rewind can roll back bash edits.
	Snap *FileSnapshotRecorder
	// OnFilesMutated, when non-nil, receives repo-relative slash paths modified
	// by a foreground command so DeliveryGate / EvidenceStore / semantic tools
	// stay accurate under bash-only mode.
	OnFilesMutated func(paths []string)
}

// bashToolArgs is the decoded argument shape for BashTool.
type bashToolArgs struct {
	// Command is the shell command line to run.
	Command string `json:"command"`
	// TimeoutMs optionally overrides the default timeout (milliseconds).
	TimeoutMs int `json:"timeout_ms,omitempty"`
	// RunInBackground detaches the command from the turn: it keeps running after
	// Execute returns, and its output is drained later via bash_output. A
	// background command has no default timeout (so dev servers/watchers run
	// indefinitely); timeout_ms still caps it if given.
	RunInBackground bool `json:"run_in_background,omitempty"`
}

// Name implements AgentTool.
func (t *BashTool) Name() string { return "bash" }

// Description implements AgentTool.
func (t *BashTool) Description() string {
	return "Run a shell command (streams stdout/stderr; non-zero exit is an error). Set run_in_background=true for long jobs (use bash_output/kill_bash)."
}

// Schema implements AgentTool.
func (t *BashTool) Schema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "command":    {"type": "string", "description": "Shell command."},
    "timeout_ms": {"type": "integer", "description": "Timeout ms (max 10m).", "minimum": 0},
    "run_in_background": {"type": "boolean", "description": "Detach and return bash_id."}
  },
  "required": ["command"],
  "additionalProperties": false
}`)
}

// ExecutionMode implements AgentTool. Commands can have side effects → sequential.
func (t *BashTool) ExecutionMode() agentcore.ToolExecutionMode {
	return agentcore.ToolExecutionSequential
}

// shellLookPath resolves a program on PATH. It is a package var so tests can
// simulate a Windows box with or without bash installed.
var shellLookPath = exec.LookPath

// resolveShell picks the interpreter and the flag that makes it read the command
// from the next argument. An explicit shell (BashTool.Shell) is always honored as
// a POSIX-style "<shell> -c <command>".
//
// On Windows with no explicit shell, the naive "bash -c" hardcode fails on stock
// machines that have no bash on PATH — the model then retries bash blindly and
// every call errors (issue #518). So we prefer a real bash when one is present
// (Git Bash / WSL / MSYS), since commands are authored in bash syntax, and fall
// back to PowerShell, then cmd, so a command still runs on a bare Windows box.
func resolveShell(explicit, goos string, lookPath func(string) (string, error)) (shell, flag string) {
	if explicit != "" {
		return explicit, "-c"
	}
	if goos == "windows" {
		if p, err := lookPath("bash"); err == nil {
			return p, "-c"
		}
		if p, err := lookPath("powershell"); err == nil {
			return p, "-Command"
		}
		return "cmd", "/C"
	}
	return "bash", "-c"
}

// streamUpdateInterval throttles live tool_execution_update callbacks so a
// noisy command cannot flood the consumer or trigger O(N²) string snapshots.
const streamUpdateInterval = 50 * time.Millisecond

// boundedOutput keeps at most maxBytes of combined output (half head + half
// rolling tail) while tracking how many middle bytes were dropped.
type boundedOutput struct {
	mu       sync.Mutex
	headCap  int
	tailCap  int
	head     []byte
	tail     []byte
	tailPos  int
	tailFull bool
	dropped  int64

	onUpdate   agentcore.ToolUpdateFunc
	lastEmit   time.Time
	hasEmitted bool
	dirty      bool
}

func newBoundedOutput(maxBytes int, onUpdate agentcore.ToolUpdateFunc) *boundedOutput {
	half := maxBytes / 2
	return &boundedOutput{
		headCap:  half,
		tailCap:  maxBytes - half,
		onUpdate: onUpdate,
	}
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	var snapshot string
	emit := false

	b.mu.Lock()
	rem := p
	if len(b.head) < b.headCap {
		take := min(len(rem), b.headCap-len(b.head))
		b.head = append(b.head, rem[:take]...)
		rem = rem[take:]
	}
	if len(rem) > 0 && b.tailCap > 0 {
		if len(rem) >= b.tailCap {
			if b.tailFull {
				b.dropped += int64(b.tailCap)
			} else {
				b.dropped += int64(len(b.tail))
			}
			b.dropped += int64(len(rem) - b.tailCap)
			if len(b.tail) != b.tailCap {
				b.tail = make([]byte, b.tailCap)
			}
			copy(b.tail, rem[len(rem)-b.tailCap:])
			b.tailPos = 0
			b.tailFull = true
		} else {
			for _, c := range rem {
				if !b.tailFull {
					if len(b.tail) < b.tailCap {
						b.tail = append(b.tail, c)
						if len(b.tail) == b.tailCap {
							b.tailFull = true
							b.tailPos = 0
						}
						continue
					}
				}
				b.dropped++
				b.tail[b.tailPos] = c
				b.tailPos = (b.tailPos + 1) % b.tailCap
			}
		}
	} else if len(rem) > 0 {
		b.dropped += int64(len(rem))
	}
	b.dirty = true
	now := time.Now()
	if b.onUpdate != nil && (!b.hasEmitted || now.Sub(b.lastEmit) >= streamUpdateInterval) {
		snapshot = b.renderLocked()
		b.hasEmitted = true
		b.lastEmit = now
		b.dirty = false
		emit = true
	}
	b.mu.Unlock()

	if emit {
		b.onUpdate(agentcore.AgentToolResult{Content: agentcore.ContentList{agentcore.NewTextContent(snapshot)}})
	}
	return len(p), nil
}

func (b *boundedOutput) renderLocked() string {
	var tail []byte
	if b.tailFull && len(b.tail) > 0 {
		tail = make([]byte, len(b.tail))
		n := copy(tail, b.tail[b.tailPos:])
		copy(tail[n:], b.tail[:b.tailPos])
	} else {
		tail = b.tail
	}
	if b.dropped == 0 {
		if len(tail) == 0 {
			return string(b.head)
		}
		out := make([]byte, len(b.head)+len(tail))
		n := copy(out, b.head)
		copy(out[n:], tail)
		return string(out)
	}
	h := trimUTF8Prefix(string(b.head))
	t := trimUTF8Suffix(string(tail))
	removed := b.dropped + int64(len(b.head)-len(h)) + int64(len(tail)-len(t))
	return h + fmt.Sprintf("\n[truncated %d bytes]\n", removed) + t
}

func (b *boundedOutput) Flush() string {
	b.mu.Lock()
	snapshot := b.renderLocked()
	emit := b.onUpdate != nil && b.dirty
	if emit {
		b.hasEmitted = true
		b.lastEmit = time.Now()
		b.dirty = false
	}
	b.mu.Unlock()
	if emit {
		b.onUpdate(agentcore.AgentToolResult{Content: agentcore.ContentList{agentcore.NewTextContent(snapshot)}})
	}
	return snapshot
}

// Execute implements AgentTool. It streams combined stdout/stderr via onUpdate,
// enforces a timeout, and kills the process group on context cancellation. A
// non-zero exit returns a Go error (→ isError) carrying the exit code and output.
func (t *BashTool) Execute(ctx context.Context, id string, args json.RawMessage, onUpdate agentcore.ToolUpdateFunc) (agentcore.AgentToolResult, error) {
	a, bad := decodeArgs[bashToolArgs](args, "bash")
	if bad != nil {
		return *bad, nil
	}
	if a.Command == "" {
		return errorResult("bash: command is required"), nil
	}

	if a.RunInBackground {
		return t.startBackground(a)
	}

	timeout := bashDefaultTimeout
	if a.TimeoutMs > 0 {
		timeout = time.Duration(a.TimeoutMs) * time.Millisecond
	}
	if timeout > bashMaxTimeout {
		timeout = bashMaxTimeout
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	shell, flag := resolveShell(t.Shell, runtime.GOOS, shellLookPath)
	cmd := exec.CommandContext(runCtx, shell, flag, a.Command)
	configureProcessGroup(cmd)
	if t.Dir != "" {
		cmd.Dir = t.Dir
	}

	sw := newBoundedOutput(bashMaxOutputBytes, onUpdate)
	cmd.Stdout = sw
	cmd.Stderr = sw

	beforeTree := t.Snap.BeforeBash()
	err := cmd.Run()
	output := sw.Flush()
	var changed []string
	var diff string
	if beforeTree != "" {
		changed, diff = t.Snap.AfterBashWithDiff(beforeTree, 32*1024)
		if len(changed) > 0 && t.OnFilesMutated != nil {
			t.OnFilesMutated(changed)
		}
	}
	makeDetails := func(exitCode int) map[string]any {
		d := map[string]any{"exitCode": exitCode}
		if len(changed) > 0 {
			d["modified_files"] = changed
		}
		if diff != "" {
			d["diff"] = diff
		}
		return d
	}

	// Context cancellation / timeout takes precedence in the message.
	if runCtx.Err() == context.DeadlineExceeded {
		return agentcore.AgentToolResult{Content: agentcore.ContentList{agentcore.NewTextContent(output)}},
			fmt.Errorf("bash: command timed out after %s\n%s", timeout, output)
	}
	if ctx.Err() == context.Canceled {
		return agentcore.AgentToolResult{Content: agentcore.ContentList{agentcore.NewTextContent(output)}},
			fmt.Errorf("bash: command canceled\n%s", output)
	}

	// A missing interpreter (no bash/powershell/cmd on PATH) surfaces as an
	// *exec.Error before the command ever runs. Report it with actionable
	// guidance instead of a bare "code -1", so the model stops retrying blindly.
	var execErr *exec.Error
	if errors.As(err, &execErr) {
		return agentcore.AgentToolResult{Content: agentcore.ContentList{agentcore.NewTextContent(output)}},
			fmt.Errorf("bash: could not start shell %q: %v. On Windows install Git Bash or WSL (or configure a shell); commands are bash syntax", shell, execErr.Err)
	}

	if err != nil {
		exitCode := -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			exitCode = ee.ExitCode()
		}
		return agentcore.AgentToolResult{
				Content: agentcore.ContentList{agentcore.NewTextContent(output)},
				Details: makeDetails(exitCode),
			},
			fmt.Errorf("bash: command exited with code %d\n%s", exitCode, output)
	}

	return agentcore.AgentToolResult{
		Content: agentcore.ContentList{agentcore.NewTextContent(output)},
		Details: makeDetails(0),
	}, nil
}

// startBackground launches the command detached from the turn context and
// returns immediately with a bash_id. The job runs under its own cancelable
// context (rooted at context.Background(), not the turn ctx which is canceled
// when the turn ends), so it survives past Execute. A background command has no
// default timeout — a dev server or watcher is expected to run indefinitely —
// but an explicit timeout_ms still caps it. Its combined output accumulates in
// the job's buffer for bash_output to drain; kill_bash cancels its context.
func (t *BashTool) startBackground(a bashToolArgs) (agentcore.AgentToolResult, error) {
	if t.Jobs == nil {
		return errorResult("bash: run_in_background is not available in this environment"), nil
	}

	parentCtx := t.Jobs.baseContext()
	var jobCtx context.Context
	var cancel context.CancelFunc
	if a.TimeoutMs > 0 {
		timeout := time.Duration(a.TimeoutMs) * time.Millisecond
		if timeout > bashMaxTimeout {
			timeout = bashMaxTimeout
		}
		jobCtx, cancel = context.WithTimeout(parentCtx, timeout)
	} else {
		jobCtx, cancel = context.WithCancel(parentCtx)
	}

	shell, flag := resolveShell(t.Shell, runtime.GOOS, shellLookPath)
	cmd := exec.CommandContext(jobCtx, shell, flag, a.Command)
	configureProcessGroup(cmd)
	if t.Dir != "" {
		cmd.Dir = t.Dir
	}

	job := t.Jobs.create(a.Command, cancel)
	w := job.writer()
	cmd.Stdout = w
	cmd.Stderr = w

	if err := cmd.Start(); err != nil {
		cancel()
		job.finish(-1, err.Error())
		return errorResult(fmt.Sprintf("bash: could not start background command: %v", err)), nil
	}

	go func() {
		err := cmd.Wait()
		cancel()
		exitCode := 0
		errMsg := ""
		if err != nil {
			exitCode = -1
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				exitCode = ee.ExitCode()
			}
			errMsg = err.Error()
		}
		job.finish(exitCode, errMsg)
	}()

	msg := fmt.Sprintf("started background command %s: %s\nuse bash_output %q to read its output, kill_bash %q to stop it", job.ID, a.Command, job.ID, job.ID)
	return agentcore.AgentToolResult{
		Content: agentcore.ContentList{agentcore.NewTextContent(msg)},
		Details: map[string]any{"bash_id": job.ID, "background": true},
	}, nil
}
