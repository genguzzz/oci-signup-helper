//go:build linux

package sysinfo

import "syscall"

// shmUsage is _shm_usage(): statvfs of /dev/shm, nil when unavailable.
func shmUsage(path string) map[string]any {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return nil
	}
	total := int64(st.Blocks) * int64(st.Frsize)
	return map[string]any{"total": total, "used": total - int64(st.Bavail)*int64(st.Frsize)}
}
