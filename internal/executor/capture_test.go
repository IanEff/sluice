package executor_test

import (
	"strings"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/executor"
)

func TestCapture(t *testing.T) {
	t.Parallel()

	t.Run("Write when output stays under the limit keeps every byte in order", func(t *testing.T) {
		t.Parallel()
		c := executor.NewCapture(100)
		_, _ = c.Write([]byte("one "))
		_, _ = c.Write([]byte("two"))
		if diff := cmp.Diff("one two", c.String()); diff != "" {
			t.Errorf("String() mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("Write when output passes the limit keeps the start, the end and a marker", func(t *testing.T) {
		t.Parallel()
		c := executor.NewCapture(10) // head 5, tail 5
		_, _ = c.Write([]byte("0123456789abcdefghij"))
		got := c.String()
		if !strings.HasPrefix(got, "01234\n[sluice: 10 bytes omitted]\n") || !strings.HasSuffix(got, "fghij") {
			t.Errorf("String() = %q, want the first 5 bytes, a 10-byte marker and the last 5", got)
		}
	})

	t.Run("Write when many small writes pass the limit counts every dropped byte", func(t *testing.T) {
		t.Parallel()
		c := executor.NewCapture(10)
		for range 20 {
			_, _ = c.Write([]byte("x"))
		}
		if got := c.String(); !strings.Contains(got, "[sluice: 10 bytes omitted]") {
			t.Errorf("String() = %q, want 10 bytes omitted", got)
		}
	})

	t.Run("Write when called from several goroutines loses no byte under the limit", func(t *testing.T) {
		t.Parallel()
		c := executor.NewCapture(0)
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				for range 100 {
					_, _ = c.Write([]byte("ab"))
				}
			})
		}
		wg.Wait()
		if got := len(c.String()); got != 1600 {
			t.Errorf("len(String()) = %d, want 1600", got)
		}
	})
}
