//go:build !linux

package sysinfo

import (
	"os"
	"strconv"
)

// posix_fadvise is not available (Python: os has no posix_fadvise on macOS).
var platformFadvise func(fd int) error

func openNoFollow(path string) (*os.File, error) { return os.Open(path) }

func parseFloat(s string) (float64, error) { return strconv.ParseFloat(s, 64) }
