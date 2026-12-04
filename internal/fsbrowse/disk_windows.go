//go:build windows

package fsbrowse

import (
	"fmt"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// DiskUsage returns total and available free bytes for the filesystem containing path.
func DiskUsage(path string) (totalBytes uint64, freeBytes uint64, err error) {
	totalBytes, freeBytes, _, err = DiskInfo(path)
	return totalBytes, freeBytes, err
}

// DiskInfo returns total bytes, available free bytes, and a drive/volume identifier for path.
func DiskInfo(path string) (totalBytes uint64, freeBytes uint64, driveID string, err error) {
	if path == "" {
		return 0, 0, "", fmt.Errorf("empty path")
	}
	ptr, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, "", err
	}
	var freeBytesAvailable, totalNumberOfBytes, totalNumberOfFreeBytes uint64
	if err := windows.GetDiskFreeSpaceEx(ptr, &freeBytesAvailable, &totalNumberOfBytes, &totalNumberOfFreeBytes); err != nil {
		return 0, 0, "", err
	}
	abs, absErr := filepath.Abs(path)
	if absErr != nil {
		abs = path
	}
	vol := strings.ToUpper(filepath.VolumeName(abs))
	if vol == "" {
		vol = fmt.Sprintf("size:%d", totalNumberOfBytes)
	}
	return totalNumberOfBytes, freeBytesAvailable, vol, nil
}
