package agent

import "io"

// LiveRedactorForTest is the live-copy redactor, built with a byte limit
// small enough for a test to reach.
type LiveRedactorForTest = liveRedactor

// NewLiveRedactorForTest returns a live-copy redactor writing at most limit
// bytes to w with secrets, longest first, blanked.
func NewLiveRedactorForTest(w io.Writer, secrets []string, limit int) *LiveRedactorForTest {
	return newLiveRedactor(w, secrets, limit)
}
