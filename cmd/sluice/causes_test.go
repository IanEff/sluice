package main

import (
	"strings"
	"testing"

	"github.com/ianeff/sluice/internal/orchestrator"
)

func TestHaltCauses(t *testing.T) {
	t.Parallel()

	for name, category := range map[string]orchestrator.HaltCategory{
		"haltCauses when the halt is a setup failure has advice": orchestrator.HaltSetup,
		"haltCauses when the CLI refused the edits has advice":   orchestrator.HaltRefused,
		"haltCauses when the review was inconclusive has advice": orchestrator.HaltInconclusive,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if haltCauses[category] == "" {
				t.Errorf("haltCauses[%q] is empty", category)
			}
		})
	}
}

// resume reuses the stored task, so only a new run can carry a changed one.
func TestHaltCauses_RefusedEditAdvice(t *testing.T) {
	t.Parallel()

	got := haltCauses[orchestrator.HaltRefused]
	if !strings.Contains(got, "`sluice drop`") || strings.Contains(got, "then resume") {
		t.Errorf("haltCauses[edit_refused] = %q, want advice to drop the run, not to change the task and resume", got)
	}
}
