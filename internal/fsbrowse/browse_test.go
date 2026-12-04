package fsbrowse

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestBrowseListsSubdirectoriesSorted(t *testing.T) {
	root := t.TempDir()
	_ = os.Mkdir(filepath.Join(root, "zeta"), 0o755)
	_ = os.Mkdir(filepath.Join(root, "Alpha"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "file.mkv"), []byte("x"), 0o644)

	res, err := Browse(root)
	if err != nil {
		t.Fatalf("Browse: %v", err)
	}
	if res.OS != runtime.GOOS {
		t.Fatalf("expected OS=%s, got %s", runtime.GOOS, res.OS)
	}
	if len(res.Entries) != 2 {
		t.Fatalf("expected 2 directories (files excluded), got %+v", res.Entries)
	}
	if res.Entries[0].Name != "Alpha" || res.Entries[1].Name != "zeta" {
		t.Fatalf("expected sorted [Alpha, zeta], got %+v", res.Entries)
	}
	if res.ParentPath == "" {
		t.Fatalf("expected non-empty ParentPath for temp dir %q", root)
	}
}

func TestBrowseEmptyPath(t *testing.T) {
	res, err := Browse("")
	if err != nil {
		t.Fatalf("Browse empty: %v", err)
	}
	if runtime.GOOS == "windows" {
		if len(res.Entries) == 0 {
			t.Fatal("expected at least one Windows drive root")
		}
	} else if res.CurrentPath != "/" {
		t.Fatalf("expected CurrentPath=/ on Unix, got %q", res.CurrentPath)
	}
}

func TestBrowseParentPathAndMissingDir(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "child")
	_ = os.Mkdir(sub, 0o755)

	res, err := Browse(sub)
	if err != nil {
		t.Fatalf("Browse sub: %v", err)
	}
	if res.ParentPath != filepath.Clean(root) {
		t.Fatalf("expected ParentPath=%q, got %q", filepath.Clean(root), res.ParentPath)
	}

	if _, err := Browse(filepath.Join(root, "does-not-exist")); err == nil {
		t.Fatal("expected error for missing directory")
	}
}

func TestDiskUsage(t *testing.T) {
	root := t.TempDir()
	total, free, driveID, err := DiskInfo(root)
	if err != nil {
		t.Fatalf("DiskInfo(%q): %v", root, err)
	}
	if total == 0 || free > total || driveID == "" {
		t.Fatalf("unexpected DiskInfo result: total=%d free=%d driveID=%q", total, free, driveID)
	}
	sub := filepath.Join(root, "sub")
	_ = os.Mkdir(sub, 0o755)
	_, _, subDriveID, err := DiskInfo(sub)
	if err != nil {
		t.Fatalf("DiskInfo(%q): %v", sub, err)
	}
	if subDriveID != driveID {
		t.Fatalf("expected same driveID for subdirectory, got %q vs %q", subDriveID, driveID)
	}
	if _, _, err := DiskUsage(""); err == nil {
		t.Fatal("expected error for empty path")
	}
}
