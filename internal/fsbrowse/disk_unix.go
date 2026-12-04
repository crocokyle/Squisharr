//go:build !windows

package fsbrowse

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// DiskUsage returns total and available free bytes for the filesystem containing path.
func DiskUsage(path string) (totalBytes uint64, freeBytes uint64, err error) {
	totalBytes, freeBytes, _, err = DiskInfo(path)
	return totalBytes, freeBytes, err
}

// DiskInfo returns total bytes, available free bytes, and a filesystem/device identifier for path.
func DiskInfo(path string) (totalBytes uint64, freeBytes uint64, driveID string, err error) {
	if path == "" {
		return 0, 0, "", fmt.Errorf("empty path")
	}
	var statfs unix.Statfs_t
	if err := unix.Statfs(path, &statfs); err != nil {
		return 0, 0, "", err
	}
	bsize := uint64(statfs.Bsize)
	totalBytes = statfs.Blocks * bsize
	freeBytes = statfs.Bavail * bsize

	var st unix.Stat_t
	if err := unix.Stat(path, &st); err == nil {
		driveID = fmt.Sprintf("dev:%d", st.Dev)
	} else {
		driveID = fmt.Sprintf("fs:%x:%x:%d", statfs.Fsid.Val[0], statfs.Fsid.Val[1], totalBytes)
	}
	return totalBytes, freeBytes, driveID, nil
}
