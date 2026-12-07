//go:build linux

package sysinfo

import (
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

func platformFadvise(fd int) error { return unix.Fadvise(fd, 0, 0, unix.FADV_DONTNEED) }

func openNoFollow(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
}

func parseFloat(s string) (float64, error) { return strconv.ParseFloat(s, 64) }
