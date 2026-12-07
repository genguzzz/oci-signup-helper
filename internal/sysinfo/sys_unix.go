//go:build unix

package sysinfo

import (
	"runtime"
	"syscall"
)

// maxRSSBytes is resource.getrusage(RUSAGE_SELF).ru_maxrss in bytes (KiB on Linux, bytes on macOS).
func maxRSSBytes() int64 {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return 0
	}
	if runtime.GOOS == "darwin" {
		return int64(ru.Maxrss)
	}
	return int64(ru.Maxrss) * KiB
}
