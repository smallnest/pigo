//go:build !darwin && !linux

package verification

import "os"

func peakRSS(*os.ProcessState) int64 { return 0 }
