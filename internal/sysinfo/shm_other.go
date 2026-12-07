//go:build !linux

package sysinfo

// shmUsage: /dev/shm statistics are only read on Linux.
func shmUsage(string) map[string]any { return nil }
