//go:build windows

package fsbrowse

import (
	"fmt"

	"golang.org/x/sys/windows"
)

// DiskUsage returns total and available free bytes for the filesystem containing path.
func DiskUsage(path string) (totalBytes uint64, freeBytes uint64, err error) {
	if path == "" {
		return 0, 0, fmt.Errorf("empty path")
	}
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, err
	}
	var freeBytesAvailable, totalNumberOfBytes, totalNumberOfFreeBytes uint64
	if err := windows.GetDiskFreeSpaceEx(ptr, &freeBytesAvailable, &totalNumberOfBytes, &totalNumberOfFreeBytes); err != nil {
		return 0, 0, err
	}
	return totalNumberOfBytes, freeBytesAvailable, nil
}
