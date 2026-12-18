package store

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
)

// ErrRunLocked reports that another sluice process holds a run's lock.
var ErrRunLocked = errors.New("run is in use by another sluice process")

// Lock takes the exclusive lock on run id, held in <root>/<id>/run.lock for
// as long as the returned release function has not been called or the
// process lives. The operating system drops the lock when the process dies,
// so a held lock means a live worker and a free lock on a run still in a
// working stage means the worker died. It fails with [ErrRunLocked] without
// waiting when another process holds the lock, and wraps
// [orchestrator.ErrInvalidTask] for an id [Store.Save] would refuse. The lock
// file stays on disk; a directory holding only it is not a run.
func (s *Store) Lock(id string) (release func(), err error) {
	if err := validateID(id); err != nil {
		return nil, err
	}
	dir := filepath.Join(s.rootDir, id)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "run.lock"), os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // G304: path is under the store root and id is validated
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil { //nolint:gosec // G115: file descriptors fit in int
		closeErr := f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("run %q: %w", id, ErrRunLocked)
		}
		return nil, errors.Join(err, closeErr)
	}
	return func() {
		if err := f.Close(); err != nil {
			slog.Warn("release run lock", "run", id, "err", err)
		}
	}, nil
}

// InUse reports whether another process currently holds run id's lock.
func (s *Store) InUse(id string) bool {
	release, err := s.Lock(id)
	if err != nil {
		return errors.Is(err, ErrRunLocked)
	}
	release()
	return false
}
