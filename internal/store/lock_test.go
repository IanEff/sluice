package store_test

import (
	"errors"
	"testing"

	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/store"
)

func TestStoreLock(t *testing.T) {
	t.Parallel()

	t.Run("Lock when another holder has the run refuses without waiting and works again after release", func(t *testing.T) {
		t.Parallel()
		st := store.New(t.TempDir())
		_, release, err := st.Lock("run-1")
		if err != nil {
			t.Fatalf("Lock() unexpected err: %v", err)
		}
		if _, _, err := st.Lock("run-1"); !errors.Is(err, store.ErrRunLocked) {
			t.Errorf("second Lock() err = %v, want ErrRunLocked", err)
		}
		if !st.InUse("run-1") {
			t.Error("InUse() = false while the lock is held")
		}
		release()
		if st.InUse("run-1") {
			t.Error("InUse() = true after release")
		}
		_, again, err := st.Lock("run-1")
		if err != nil {
			t.Fatalf("Lock() after release unexpected err: %v", err)
		}
		again()
	})

	t.Run("Lock when the holder writes through the descriptor is refused", func(t *testing.T) {
		t.Parallel()
		held, release, err := store.New(t.TempDir()).Lock("run-1")
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		// A writer agent inherits this descriptor, and its sandbox does not
		// check writes through a file opened outside it.
		if _, err := held.WriteString("x"); err == nil {
			t.Error("write through the lock descriptor succeeded, want a read-only file")
		}
	})

	t.Run("Lock when a different run is held does not block this one", func(t *testing.T) {
		t.Parallel()
		st := store.New(t.TempDir())
		_, release, err := st.Lock("a")
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		_, other, err := st.Lock("b")
		if err != nil {
			t.Fatalf("Lock(b) unexpected err: %v", err)
		}
		other()
	})

	t.Run("Lock when the run has no record yet leaves it out of the run list", func(t *testing.T) {
		t.Parallel()
		st := store.New(t.TempDir())
		_, release, err := st.Lock("fresh")
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		runs, err := st.List(t.Context())
		if err != nil || len(runs) != 0 {
			t.Errorf("List() = %d runs, err %v, want none and no error", len(runs), err)
		}
	})

	t.Run("Lock when the id escapes the store root is refused", func(t *testing.T) {
		t.Parallel()
		if _, _, err := store.New(t.TempDir()).Lock("../x"); !errors.Is(err, orchestrator.ErrInvalidTask) {
			t.Errorf("Lock() err = %v, want ErrInvalidTask", err)
		}
	})
}
