//go:build windows

package agenttool

import (
	"os/exec"
	"time"
)

func ConfigureProcessGroup(cmd *exec.Cmd) {
	cmd.WaitDelay = 2 * time.Second
}
