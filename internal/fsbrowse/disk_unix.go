//go:build !windows

package fsbrowse

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// DiskUsage returns total and available free bytes for the filesystem containing path.
func DiskUsage(path string) (totalBytes uint64, freeBytes uint64, err error) {
	if path == "" {
		return 0, 0, fmt.Errorf("empty path")
	}
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return 0, 0, err
	}
	bsize := uint64(stat.Bsize)
	totalBytes = stat.Blocks * bsize
	freeBytes = stat.Bavail * bsize
	return totalBytes, freeBytes, nil
}
