//go:build linux

package checks

// The free space part of the temptable_max_mmap test of mysql_stats (MySQLTuner-perl runs df -P).

import "syscall"

// statsFreeDiskBytes returns the space available to unprivileged users on the file system
// that holds dir, as the Available column of df -P reports it.
func statsFreeDiskBytes(dir string) (float64, bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, false
	}
	return float64(st.Bavail) * float64(st.Bsize), true
}
