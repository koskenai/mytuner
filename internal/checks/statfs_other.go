//go:build !linux

package checks

// fsStat holds the block and inode counts of one mounted filesystem, in bytes and files.
type fsStat struct {
	Dev                uint64
	Used, Avail, Total float64
	Files, FilesFree   uint64
}

// statFS is Linux only. The filesystem check reads /proc/mounts, which other systems do not have.
func statFS(string) (fsStat, bool) { return fsStat{}, false }
