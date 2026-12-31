package shellexec

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

// TestRunStreamsOutput verifies a command's combined stdout is streamed to the
// writer and a clean exit reports code 0 with no error.
func TestRunStreamsOutput(t *testing.T) {
	var out bytes.Buffer
	res := Run(context.Background(), "", "echo hello-shell", &out)
	if res.Err != nil {
		t.Fatalf("Run error: %v", res.Err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want 0", res.ExitCode)
	}
	if got := strings.TrimSpace(out.String()); got != "hello-shell" {
		t.Fatalf("output = %q, want %q", got, "hello-shell")
	}
}

// TestRunNonZeroExit verifies a failing command is reported through ExitCode,
// not Err, so the caller can render it as a normal result.
func TestRunNonZeroExit(t *testing.T) {
	var out bytes.Buffer
	res := Run(context.Background(), "", "exit 3", &out)
	if res.Err != nil {
		t.Fatalf("Run error: %v", res.Err)
	}
	if res.ExitCode != 3 {
		t.Fatalf("ExitCode = %d, want 3", res.ExitCode)
	}
}

// TestRunStreamsStderr verifies stderr shares the writer, so a front-end shows
// one interleaved stream.
func TestRunStreamsStderr(t *testing.T) {
	var out bytes.Buffer
	res := Run(context.Background(), "", "echo oops 1>&2", &out)
	if res.Err != nil || res.ExitCode != 0 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if got := strings.TrimSpace(out.String()); got != "oops" {
		t.Fatalf("stderr not streamed: %q", got)
	}
}

// TestRunCancelsProcessGroup verifies context cancellation tears the command
// down and is reported as Err, so a front-end can print "interrupted".
func TestRunCancelsProcessGroup(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	var out bytes.Buffer
	start := time.Now()
	res := Run(ctx, "", "sleep 30", &out)
	if res.Err == nil {
		t.Fatal("expected a cancellation error, got nil")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("cancellation took %v, want prompt teardown", elapsed)
	}
}

// TestResolveShell covers the interpreter selection: an explicit $SHELL wins on
// Unix, and Windows prefers bash then powershell then cmd.
func TestResolveShell(t *testing.T) {
	t.Setenv("SHELL", "/bin/zsh")
	if shell, flag := resolveShell("darwin", func(string) (string, error) { return "", nil }); shell != "/bin/zsh" || flag != "-c" {
		t.Fatalf("unix with $SHELL = %q %q, want /bin/zsh -c", shell, flag)
	}
	noLook := func(string) (string, error) { return "", context.Canceled }
	if shell, flag := resolveShell("windows", noLook); shell != "cmd" || flag != "/C" {
		t.Fatalf("windows bare = %q %q, want cmd /C", shell, flag)
	}
	withBash := func(name string) (string, error) {
		if name == "bash" {
			return `C:\\Program Files\\Git\\bin\\bash.exe`, nil
		}
		return "", context.Canceled
	}
	if shell, flag := resolveShell("windows", withBash); flag != "-c" || !strings.Contains(shell, "bash") {
		t.Fatalf("windows with bash = %q %q, want a bash -c", shell, flag)
	}
}

// TestLimitBufferKeepsHeadAndTail verifies the capped capture bounds memory
// while preserving both ends of the output and reporting the dropped middle.
func TestLimitBufferKeepsHeadAndTail(t *testing.T) {
	b := NewLimitBuffer(40) // 10 head + 30 tail
	payload := strings.Repeat("x", 100)
	// Write in two chunks to exercise the rolling tail across calls.
	if _, err := b.Write([]byte("HEAD" + payload)); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Write([]byte(payload + "TAIL")); err != nil {
		t.Fatal(err)
	}
	got := b.String()
	if !strings.HasPrefix(got, "HEAD") {
		t.Errorf("head not preserved: %q", got)
	}
	if !strings.HasSuffix(got, "TAIL") {
		t.Errorf("tail not preserved: %q", got)
	}
	if !strings.Contains(got, "truncated") {
		t.Errorf("missing truncation marker: %q", got)
	}
	// The whole capture stays near the cap (marker aside), never the full input.
	if len(got) > 80 {
		t.Errorf("captured %d bytes, want ~cap", len(got))
	}
}

// TestLimitBufferUnbounded verifies a non-positive limit keeps everything.
func TestLimitBufferUnbounded(t *testing.T) {
	b := NewLimitBuffer(0)
	_, _ = b.Write([]byte("abcdef"))
	if got := b.String(); got != "abcdef" {
		t.Fatalf("String = %q, want abcdef", got)
	}
}
