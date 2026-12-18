package executor

import (
	"fmt"
	"sync"
)

// DefaultCaptureBytes is the most output [Capture] keeps per stream when its
// caller passes no limit: 64 MiB, far past what a turn or a check prints in
// practice, so the operator reads what happened and not a clipped excerpt.
const DefaultCaptureBytes = 64 << 20

// captureHeadBytes is how much of the start of a stream [Capture] keeps when
// the stream outgrows its limit; the rest of the budget holds the end.
const captureHeadBytes = 1 << 20

// Capture is an [io.Writer] that remembers a command's output. Once more than
// its limit has been written it keeps the first 1 MiB and the newest bytes
// that fit, and marks the gap in [Capture.String]. It is safe for concurrent
// writers.
type Capture struct {
	mu    sync.Mutex
	limit int
	head  []byte
	tail  []byte
	// omitted counts the bytes between head and tail that were dropped.
	omitted int
}

// NewCapture returns a [Capture] that keeps at most limit bytes of a stream;
// a limit of zero or less means [DefaultCaptureBytes].
func NewCapture(limit int) *Capture {
	if limit <= 0 {
		limit = DefaultCaptureBytes
	}
	return &Capture{limit: limit}
}

// Write records p and never fails.
func (c *Capture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	n := len(p)
	headMax := min(captureHeadBytes, c.limit/2)
	if room := headMax - len(c.head); room > 0 && len(c.tail) == 0 && c.omitted == 0 {
		take := min(room, len(p))
		c.head = append(c.head, p[:take]...)
		p = p[take:]
	}
	if len(p) == 0 {
		return n, nil
	}
	tailMax := c.limit - headMax
	c.tail = append(c.tail, p...)
	if over := len(c.tail) - tailMax; over > 0 {
		c.omitted += over
		c.tail = append(c.tail[:0], c.tail[over:]...)
	}
	return n, nil
}

// String returns everything kept, with a marker line where bytes were
// dropped.
func (c *Capture) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.omitted == 0 {
		return string(c.head) + string(c.tail)
	}
	return fmt.Sprintf("%s\n[sluice: %d bytes omitted]\n%s", c.head, c.omitted, c.tail)
}
