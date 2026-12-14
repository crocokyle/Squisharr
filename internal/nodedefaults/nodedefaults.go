package nodedefaults

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
)

// magic is a 16-byte footer identifying an appended Squisharr node defaults trailer.
var magic = [16]byte{'S', 'Q', 'U', 'I', 'S', 'H', 'A', 'R', 'R', '_', 'N', 'O', 'D', 'E', 1, 0}

const maxPayloadBytes = 4096

// Config holds default connection settings embedded into a downloaded node binary.
type Config struct {
	ServerURL string `json:"server_url,omitempty"`
}

// EncodeTrailer serializes cfg into a self-delimiting footer safe to append to PE/ELF binaries.
func EncodeTrailer(cfg Config) ([]byte, error) {
	cfg.ServerURL = strings.TrimSpace(cfg.ServerURL)
	payload, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	if len(payload) > maxPayloadBytes {
		return nil, errors.New("node defaults payload too large")
	}
	out := make([]byte, len(payload)+4+len(magic))
	copy(out, payload)
	binary.LittleEndian.PutUint32(out[len(payload):], uint32(len(payload)))
	copy(out[len(payload)+4:], magic[:])
	return out, nil
}

// DecodeFromReaderAt reads an embedded defaults trailer from the end of r (with total size size).
func DecodeFromReaderAt(r io.ReaderAt, size int64) (Config, bool) {
	footerLen := int64(4 + len(magic))
	if size < footerLen {
		return Config{}, false
	}
	var footer [4 + 16]byte
	if _, err := r.ReadAt(footer[:], size-footerLen); err != nil {
		return Config{}, false
	}
	if !bytes.Equal(footer[4:], magic[:]) {
		return Config{}, false
	}
	payloadLen := binary.LittleEndian.Uint32(footer[:4])
	if payloadLen == 0 || int64(payloadLen) > maxPayloadBytes || int64(payloadLen)+footerLen > size {
		return Config{}, false
	}
	payload := make([]byte, payloadLen)
	if _, err := r.ReadAt(payload, size-footerLen-int64(payloadLen)); err != nil {
		return Config{}, false
	}
	var cfg Config
	if err := json.Unmarshal(payload, &cfg); err != nil {
		return Config{}, false
	}
	cfg.ServerURL = strings.TrimSpace(cfg.ServerURL)
	if cfg.ServerURL == "" {
		return Config{}, false
	}
	return cfg, true
}

// ReadFromExecutable inspects the currently running binary for an embedded defaults trailer.
func ReadFromExecutable() (Config, bool) {
	exePath, err := os.Executable()
	if err != nil {
		return Config{}, false
	}
	f, err := os.Open(exePath)
	if err != nil {
		return Config{}, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return Config{}, false
	}
	return DecodeFromReaderAt(f, info.Size())
}
