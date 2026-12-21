package store

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
)

// ErrRunLocked reports that a run's lock is held: by another sluice process,
// or by an agent process that one left running.
var ErrRunLocked = errors.New("run is locked by another sluice process or by an agent process one left running")

// Lock takes the exclusive lock on run id, held on <root>/<id>/run.lock. held
// is the open, read-only lock file: a process that inherits its descriptor
// keeps the run locked until it exits or closes it, even after release or the
// death of this process. release closes held. The operating system drops the
// lock once no process holds the descriptor, so a free lock on a run still in a
// working stage means neither the sluice that worked on it nor an agent that
// inherited the lock from it is still running. Lock fails with [ErrRunLocked]
// without waiting when the lock is held, and wraps
// [orchestrator.ErrInvalidTask] for an id [Store.Save] would refuse. The lock
// file stays on disk; a directory holding only it is not a run.
func (s *Store) Lock(id string) (held *os.File, release func(), err error) {
	if err := validateID(id); err != nil {
		return nil, nil, err
	}
	dir := filepath.Join(s.rootDir, id)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, nil, err
	}
	path := filepath.Join(dir, "run.lock")
	// Read-only, because an agent inherits this descriptor and its sandbox does
	// not check writes through a file opened outside it. flock needs no more.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDONLY, 0o600) //nolint:gosec // G304: path is under the store root and id is validated
	if err != nil {
		return nil, nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil { //nolint:gosec // G115: file descriptors fit in int
		closeErr := f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, nil, fmt.Errorf("run %q: %w; wait for it to finish or stop it, then retry (`lsof %q` lists the processes holding the lock)", id, ErrRunLocked, path)
		}
		return nil, nil, errors.Join(err, closeErr)
	}
	return f, func() {
		if err := f.Close(); err != nil {
			slog.Warn("release run lock", "run", id, "err", err)
		}
	}, nil
}

// InUse reports whether run id's lock is currently held.
func (s *Store) InUse(id string) bool {
	_, release, err := s.Lock(id)
	if err != nil {
		return errors.Is(err, ErrRunLocked)
	}
	release()
	return false
}
