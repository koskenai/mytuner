//go:build linux

package checks

import "syscall"

// fsStat holds the block and inode counts of one mounted filesystem, in bytes and files.
type fsStat struct {
	Dev                uint64
	Used, Avail, Total float64
	Files, FilesFree   uint64
}

// statFS reads the counts of the filesystem at mnt. It returns false for a filesystem with no blocks.
func statFS(mnt string) (fsStat, bool) {
	var st syscall.Statfs_t
	if syscall.Statfs(mnt, &st) != nil || st.Blocks == 0 {
		return fsStat{}, false
	}
	var out fsStat
	var fst syscall.Stat_t
	if syscall.Stat(mnt, &fst) == nil {
		out.Dev = uint64(fst.Dev)
	}
	bs := float64(st.Frsize)
	if bs == 0 {
		bs = float64(st.Bsize)
	}
	out.Used = float64(st.Blocks-st.Bfree) * bs
	out.Avail = float64(st.Bavail) * bs
	out.Total = float64(st.Blocks) * bs
	out.Files, out.FilesFree = st.Files, st.Ffree
	return out, true
}
