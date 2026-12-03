package scanner

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"os"
)

const fingerprintSampleBytes = 64 * 1024

// FastFingerprint computes a fast SHA-256 fingerprint from the file's size plus
// its first, middle, and last 64 KiB chunks (or the full file if <= 192 KiB).
// This enables fast duplicate detection and rename tracking without full-file reads.
func FastFingerprint(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	size := info.Size()

	h := sha256.New()
	var sizeBuf [8]byte
	binary.BigEndian.PutUint64(sizeBuf[:], uint64(size))
	_, _ = h.Write(sizeBuf[:])

	if size <= fingerprintSampleBytes*3 {
		if _, err := io.Copy(h, f); err != nil {
			return "", err
		}
		return hex.EncodeToString(h.Sum(nil)), nil
	}

	buf := make([]byte, fingerprintSampleBytes)
	offsets := []int64{
		0,
		(size - fingerprintSampleBytes) / 2,
		size - fingerprintSampleBytes,
	}
	for _, off := range offsets {
		if _, err := f.Seek(off, io.SeekStart); err != nil {
			return "", err
		}
		n, err := io.ReadFull(f, buf)
		if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
			return "", err
		}
		_, _ = h.Write(buf[:n])
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
