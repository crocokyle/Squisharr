package scanner

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/crocokyle/Squisharr/internal/db"
)

func TestFastFingerprintSmallAndLargeFiles(t *testing.T) {
	dir := t.TempDir()
	small := filepath.Join(dir, "small.mkv")
	if err := os.WriteFile(small, []byte("hello squisharr"), 0o644); err != nil {
		t.Fatal(err)
	}
	fpSmall, err := FastFingerprint(small)
	if err != nil || fpSmall == "" {
		t.Fatalf("FastFingerprint(small): fp=%q err=%v", fpSmall, err)
	}

	large := filepath.Join(dir, "large.mkv")
	data := bytes.Repeat([]byte("A"), 300*1024)
	if err := os.WriteFile(large, data, 0o644); err != nil {
		t.Fatal(err)
	}
	fpLarge1, err := FastFingerprint(large)
	if err != nil || fpLarge1 == "" {
		t.Fatalf("FastFingerprint(large): fp=%q err=%v", fpLarge1, err)
	}

	// Mutating the tail changes the fingerprint.
	data[len(data)-1] = 'Z'
	if err := os.WriteFile(large, data, 0o644); err != nil {
		t.Fatal(err)
	}
	fpLarge2, err := FastFingerprint(large)
	if err != nil {
		t.Fatal(err)
	}
	if fpLarge1 == fpLarge2 {
		t.Fatalf("expected fingerprint to change when tail byte changes")
	}
}

func TestFindMediaFileByContentHash(t *testing.T) {
	store, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	prof, _ := store.CreateProfile("P", `{}`)
	lib, _ := store.CreateLibrary("L", []string{"/media"}, prof.ID, true, false)

	mf := &db.MediaFile{
		LibraryID:             lib.ID,
		Path:                  "/media/original.mkv",
		SizeBytes:             1234,
		MtimeNS:               5678,
		ContentHash:           "abc123",
		Status:                db.FileStatusIgnored,
		IgnoredProfileVersion: 3,
		IgnoredSizeBytes:      1234,
		IgnoredMtimeNS:        5678,
	}
	if err := store.UpsertMediaFile(mf); err != nil {
		t.Fatalf("UpsertMediaFile: %v", err)
	}
	got, err := store.FindMediaFileByContentHash(lib.ID, "abc123")
	if err != nil {
		t.Fatalf("FindMediaFileByContentHash: %v", err)
	}
	if got.Status != db.FileStatusIgnored || got.IgnoredProfileVersion != 3 {
		t.Fatalf("expected ignored status/version preserved, got %+v", got)
	}
}
