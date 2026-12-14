package nodedefaults

import (
	"bytes"
	"testing"
)

func TestTrailerRoundTrip(t *testing.T) {
	base := []byte("MZ\x90\x00fake-executable-bytes")
	trailer, err := EncodeTrailer(Config{ServerURL: "mint-docker-01:9494"})
	if err != nil {
		t.Fatalf("EncodeTrailer: %v", err)
	}
	combined := append(append([]byte(nil), base...), trailer...)

	cfg, ok := DecodeFromReaderAt(bytes.NewReader(combined), int64(len(combined)))
	if !ok {
		t.Fatal("expected embedded config to decode")
	}
	if cfg.ServerURL != "mint-docker-01:9494" {
		t.Fatalf("got ServerURL %q, want %q", cfg.ServerURL, "mint-docker-01:9494")
	}

	if _, ok := DecodeFromReaderAt(bytes.NewReader(base), int64(len(base))); ok {
		t.Fatal("expected plain binary without trailer not to decode")
	}
}
