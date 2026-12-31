//go:build windows

package shellexec

import (
	"os/exec"
	"time"
)

// configureProcessGroup bounds pipe-close wait on Windows. Windows has no
// process-group kill equivalent here, so cancellation kills only the shell
// wrapper (matching the bash tool's Windows behavior).
func configureProcessGroup(cmd *exec.Cmd) {
	cmd.WaitDelay = 2 * time.Second
}
