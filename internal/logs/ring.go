package logs

import (
	"bytes"
	"sync"
)

// RingBuffer is a thread-safe fixed-capacity circular byte buffer for retaining recent log output.
type RingBuffer struct {
	mu      sync.Mutex
	buf     []byte
	pos     int
	wrapped bool
}

// NewRingBuffer creates a RingBuffer with capacity capBytes (defaults to 2 MiB if <= 0).
func NewRingBuffer(capBytes int) *RingBuffer {
	if capBytes <= 0 {
		capBytes = 2 << 20
	}
	return &RingBuffer{
		buf: make([]byte, capBytes),
	}
}

// Write appends p to the ring buffer, overwriting the oldest bytes when full.
func (r *RingBuffer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	capLen := len(r.buf)
	if len(p) >= capLen {
		copy(r.buf, p[len(p)-capLen:])
		r.pos = 0
		r.wrapped = true
		return len(p), nil
	}

	first := capLen - r.pos
	if len(p) <= first {
		copy(r.buf[r.pos:], p)
		r.pos += len(p)
		if r.pos == capLen {
			r.pos = 0
			r.wrapped = true
		}
		return len(p), nil
	}

	copy(r.buf[r.pos:], p[:first])
	rem := len(p) - first
	copy(r.buf[:rem], p[first:])
	r.pos = rem
	r.wrapped = true
	return len(p), nil
}

// String returns the retained log text in chronological order.
func (r *RingBuffer) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()

	if !r.wrapped {
		return string(r.buf[:r.pos])
	}
	out := make([]byte, len(r.buf))
	n := copy(out, r.buf[r.pos:])
	copy(out[n:], r.buf[:r.pos])
	// Trim any truncated first line when wrapped mid-line.
	if idx := bytes.IndexByte(out, '\n'); idx >= 0 && idx+1 < len(out) {
		return string(out[idx+1:])
	}
	return string(out)
}
