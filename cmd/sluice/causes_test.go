package main

import (
	"testing"

	"github.com/ianeff/sluice/internal/orchestrator"
)

func TestHaltCauses(t *testing.T) {
	t.Parallel()

	for name, category := range map[string]orchestrator.HaltCategory{
		"haltCauses when the halt is a setup failure has advice": orchestrator.HaltSetup,
		"haltCauses when the CLI refused the edits has advice":   orchestrator.HaltRefused,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if haltCauses[category] == "" {
				t.Errorf("haltCauses[%q] is empty", category)
			}
		})
	}
}
