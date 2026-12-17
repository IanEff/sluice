package main

import (
	"os"
	"testing"

	"github.com/ianeff/sluice/internal/executor"
)

// TestMain lets this test binary serve as the executor's trampoline when the
// in-process CLI tests start agent turns and verify commands, the way the
// compiled sluice binary does through run.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == executor.TrampolineArg {
		os.Exit(executor.RunTrampoline(os.Args[2:]))
	}
	os.Exit(m.Run())
}
