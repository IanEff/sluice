package orchestrator_test

import (
	"testing"

	"github.com/ianeff/sluice/internal/orchestrator"
)

func TestRunStatusIsTerminalForRun(t *testing.T) {
	cases := map[string]struct {
		status orchestrator.RunStatus
		want   bool
	}{
		"IsTerminalForRun when status is queued returns false":     {status: orchestrator.StatusQueued, want: false},
		"IsTerminalForRun when status is writing returns false":    {status: orchestrator.StatusWriting, want: false},
		"IsTerminalForRun when status is verifying returns false":  {status: orchestrator.StatusVerifying, want: false},
		"IsTerminalForRun when status is reviewing returns false":  {status: orchestrator.StatusReviewing, want: false},
		"IsTerminalForRun when status is needs_human returns true": {status: orchestrator.StatusNeedsHuman, want: true},
		"IsTerminalForRun when status is halted returns true":      {status: orchestrator.StatusHalted, want: true},
		"IsTerminalForRun when status is landed returns true":      {status: orchestrator.StatusLanded, want: true},
		"IsTerminalForRun when status is dropped returns true":     {status: orchestrator.StatusDropped, want: true},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := tc.status.IsTerminalForRun(); got != tc.want {
				t.Errorf("RunStatus(%q).IsTerminalForRun() = %v, want %v", tc.status, got, tc.want)
			}
		})
	}
}
