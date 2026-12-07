//go:build !unix

package sysinfo

// maxRSSBytes: getrusage is unavailable on this platform.
func maxRSSBytes() int64 { return 0 }
