package verify_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ianeff/sluice/internal/executor"
	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/verify"
)

// confinedOnly claims to confine and must never be asked to run anything.
type confinedOnly struct{ t *testing.T }

func (c confinedOnly) Mode(bool) (executor.Mode, error) { return executor.Confined, nil }

func (c confinedOnly) Run(context.Context, executor.Request) executor.Outcome {
	c.t.Error("a command ran although its environment could not be prepared")
	return executor.Outcome{}
}

func TestFloorRunFloor_SetupFailure(t *testing.T) {
	cases := map[string]struct{ key, value string }{
		"RunFloor when the operator's home cannot be resolved fails as setup": {"HOME", ""},
		"RunFloor when the scratch tree cannot be created fails as setup":     {"TMPDIR", "/sluice-no-such-dir"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv(tc.key, tc.value)
			_, err := verify.New(confinedOnly{t}).RunFloor(t.Context(), orchestrator.VerifySpec{
				WorktreeDir: dir, Commands: [][]string{{"true"}}, Timeout: time.Second,
			})
			if !errors.Is(err, orchestrator.ErrSetupFailed) || !errors.Is(err, verify.ErrCheckNotRun) {
				t.Errorf("RunFloor() err = %v, want ErrSetupFailed and ErrCheckNotRun", err)
			}
		})
	}
}
