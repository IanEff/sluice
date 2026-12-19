package main

import (
	"log/slog"
	"os"
	"testing"

	"github.com/ianeff/sluice/internal/executor"
)

// TestMain lets this test binary serve as the executor's trampoline when the
// in-process CLI tests start agent turns and verify commands, the way the
// compiled sluice binary does through run, and points XDG_STATE_HOME at a
// throwaway directory so provisioned worktrees stay out of the host state dir.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == executor.TrampolineArg {
		os.Exit(executor.RunTrampoline(os.Args[2:]))
	}
	stateDir, err := os.MkdirTemp("", "sluice-cli-test-state-*")
	if err != nil {
		slog.Error("create test XDG_STATE_HOME", "err", err)
		os.Exit(1)
	}
	if err := os.Setenv("XDG_STATE_HOME", stateDir); err != nil {
		if rmErr := os.RemoveAll(stateDir); rmErr != nil {
			slog.Warn("remove test XDG_STATE_HOME", "path", stateDir, "err", rmErr)
		}
		slog.Error("set test XDG_STATE_HOME", "err", err)
		os.Exit(1)
	}
	code := m.Run()
	if err := os.RemoveAll(stateDir); err != nil {
		slog.Warn("remove test XDG_STATE_HOME", "path", stateDir, "err", err)
	}
	os.Exit(code)
}
