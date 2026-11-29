//go:build !linux

package checks

// statsFreeDiskBytes is not available outside Linux.
func statsFreeDiskBytes(string) (float64, bool) { return 0, false }
