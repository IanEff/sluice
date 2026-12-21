package orchestrator_test

import (
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/orchestrator"
)

// A record written before a vendor was refused still names it, and continuing
// such a run could pay for a turn that can never be followed by the next one.
func TestEngineResumeUnsupportedVendor(t *testing.T) {
	t.Parallel()

	agy := orchestrator.AgentPin{Vendor: "agy", Model: "gemini-2.5-pro-001"}
	halted := orchestrator.Run{ID: "old", Status: orchestrator.StatusHalted, HaltKind: orchestrator.HaltInfra, LastStage: orchestrator.StatusWriting}

	cases := map[string]struct {
		run     orchestrator.Run
		asAgy   func(*orchestrator.Config)
		prepare func(*orchestrator.Engine, *orchestrator.Run) error
	}{
		"PrepareResume when the writer is agy refuses and leaves the run alone": {
			run:     halted,
			asAgy:   func(c *orchestrator.Config) { c.Writer = agy },
			prepare: (*orchestrator.Engine).PrepareResume,
		},
		"PrepareResume when the reviewer is agy refuses before the writer is paid": {
			run:     halted,
			asAgy:   func(c *orchestrator.Config) { c.Reviewer = agy },
			prepare: (*orchestrator.Engine).PrepareResume,
		},
		"RecoverInterrupted when the reviewer is agy refuses and leaves the run alone": {
			run:     orchestrator.Run{ID: "old", Status: orchestrator.StatusWriting},
			asAgy:   func(c *orchestrator.Config) { c.Reviewer = agy },
			prepare: (*orchestrator.Engine).RecoverInterrupted,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := tc.run
			r.Config = validTestConfig()
			tc.asAgy(&r.Config)
			before := r

			err := tc.prepare(&orchestrator.Engine{}, &r)
			if !errors.Is(err, orchestrator.ErrResumeRefused) || !errors.Is(err, orchestrator.ErrVendorUnsupported) {
				t.Fatalf("err = %v, want ErrResumeRefused and ErrVendorUnsupported", err)
			}
			if diff := cmp.Diff(before, r); diff != "" {
				t.Errorf("run changed (-want +got):\n%s", diff)
			}
		})
	}
}
