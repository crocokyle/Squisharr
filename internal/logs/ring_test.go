package logs

import "testing"

func TestRingBufferWrap(t *testing.T) {
	rb := NewRingBuffer(16)
	_, _ = rb.Write([]byte("line1\n"))
	_, _ = rb.Write([]byte("line2\n"))
	if got := rb.String(); got != "line1\nline2\n" {
		t.Fatalf("unexpected unwrapped output: %q", got)
	}
	_, _ = rb.Write([]byte("line3-long\n"))
	got := rb.String()
	if got != "line3-long\n" {
		t.Fatalf("expected clean wrapped line boundary, got %q", got)
	}
}
