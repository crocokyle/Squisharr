package fsbrowse

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// Entry represents a directory entry returned by Browse.
type Entry struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	IsDir bool   `json:"is_dir"`
}

// BrowseResult describes the contents of a directory (or drive roots on Windows).
type BrowseResult struct {
	CurrentPath string  `json:"current_path"`
	ParentPath  string  `json:"parent_path,omitempty"`
	OS          string  `json:"os"`
	Entries     []Entry `json:"entries"`
}

// Browse lists subdirectories at path on the local host (Linux, macOS, or Windows).
// When path is empty, Windows lists available drive roots and Unix starts at "/".
func Browse(path string) (BrowseResult, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		if runtime.GOOS == "windows" {
			return listWindowsDrives(), nil
		}
		trimmed = "/"
	}

	clean := filepath.Clean(trimmed)
	dirEntries, err := os.ReadDir(clean)
	if err != nil {
		return BrowseResult{}, fmt.Errorf("read directory %q: %w", clean, err)
	}

	entries := make([]Entry, 0, len(dirEntries))
	for _, de := range dirEntries {
		isDir := de.IsDir()
		if !isDir && (de.Type()&os.ModeSymlink != 0) {
			if info, statErr := os.Stat(filepath.Join(clean, de.Name())); statErr == nil && info.IsDir() {
				isDir = true
			}
		}
		if !isDir {
			continue
		}
		entries = append(entries, Entry{
			Name:  de.Name(),
			Path:  filepath.Join(clean, de.Name()),
			IsDir: true,
		})
	}
	sort.Slice(entries, func(i, j int) bool {
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})

	return BrowseResult{
		CurrentPath: clean,
		ParentPath:  parentDir(clean),
		OS:          runtime.GOOS,
		Entries:     entries,
	}, nil
}

func parentDir(clean string) string {
	if runtime.GOOS == "windows" {
		vol := filepath.VolumeName(clean)
		if vol != "" && (clean == vol || clean == vol+`\`) {
			return ""
		}
		parent := filepath.Dir(clean)
		if parent == clean {
			return ""
		}
		return parent
	}
	if clean == "/" || clean == "." {
		return ""
	}
	parent := filepath.Dir(clean)
	if parent == clean {
		return ""
	}
	return parent
}

func listWindowsDrives() BrowseResult {
	entries := make([]Entry, 0, 8)
	for letter := 'A'; letter <= 'Z'; letter++ {
		root := fmt.Sprintf("%c:\\", letter)
		if _, err := os.Stat(root); err == nil {
			entries = append(entries, Entry{
				Name:  root,
				Path:  root,
				IsDir: true,
			})
		}
	}
	return BrowseResult{
		CurrentPath: "",
		ParentPath:  "",
		OS:          runtime.GOOS,
		Entries:     entries,
	}
}
