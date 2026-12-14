package vsr

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestManagerReadyMarkerVersion(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "vsr")
	if err := os.MkdirAll(filepath.Join(base, "models"), 0o755); err != nil {
		t.Fatal(err)
	}
	m := NewManager(dir)
	if m.IsInstalled() {
		t.Fatal("expected fresh manager not to be installed")
	}

	if err := os.MkdirAll(filepath.Dir(m.venvPythonPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.venvPythonPath(), []byte("py"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.runnerScriptPath(), []byte(vsrRunnerPy), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.lamaModelPath(), []byte("weights"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Old version 3 marker should require upgrade to version 4.
	v3, _ := json.Marshal(map[string]any{"version": 3})
	if err := os.WriteFile(m.readyMarkerPath(), v3, 0o644); err != nil {
		t.Fatal(err)
	}
	if NewManager(dir).IsInstalled() {
		t.Fatal("expected v3 marker not to satisfy v4 ready check")
	}

	// Version 4 marker with all required files should be marked installed.
	v4, _ := json.Marshal(map[string]any{"version": 4})
	if err := os.WriteFile(m.readyMarkerPath(), v4, 0o644); err != nil {
		t.Fatal(err)
	}
	if !NewManager(dir).IsInstalled() {
		t.Fatal("expected v4 marker with required files to be installed")
	}
}
