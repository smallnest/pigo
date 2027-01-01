//go:build darwin || linux

package verification

import (
	"os"
	"runtime"
	"syscall"
)

// The OS reports peak resident set size for the launched command, not the
// sum of simultaneously live allocations across the entire process tree.
func peakRSS(state *os.ProcessState) int64 {
	if state == nil {
		return 0
	}
	usage, ok := state.SysUsage().(*syscall.Rusage)
	if !ok || usage == nil {
		return 0
	}
	n := int64(usage.Maxrss)
	if runtime.GOOS == "linux" {
		n *= 1024
	}
	return n
}
