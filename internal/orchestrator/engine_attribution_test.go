package orchestrator_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/ianeff/sluice/internal/orchestrator"
)

func TestEngineSetupFailureAttribution(t *testing.T) {
	t.Parallel()

	setup := fmt.Errorf("create scratch dir: no space left on device: %w", orchestrator.ErrSetupFailed)

	cases := map[string]struct {
		verifier *stubVerifier
		agents   *stubAgents
		stage    orchestrator.RunStatus
	}{
		"StartNew when the floor cannot be prepared on the base halts as setup at baselining": {
			verifier: &stubVerifier{baselines: []orchestrator.VerifyResult{{}}, baselineErr: setup},
			agents:   &stubAgents{},
			stage:    orchestrator.StatusBaselining,
		},
		"StartNew when the writer turn cannot be prepared halts as setup at writing": {
			verifier: &stubVerifier{},
			agents:   &stubAgents{writerErrs: []error{setup}},
			stage:    orchestrator.StatusWriting,
		},
		"StartNew when the floor cannot be prepared after the writer halts as setup at verifying": {
			verifier: &stubVerifier{errs: []error{setup}},
			agents:   &stubAgents{},
			stage:    orchestrator.StatusVerifying,
		},
		"StartNew when the reviewer turn cannot be prepared halts as setup at reviewing": {
			verifier: &stubVerifier{},
			agents:   &stubAgents{reviewErr: setup},
			stage:    orchestrator.StatusReviewing,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := startEvidenceRun(t, tc.verifier, tc.agents)
			if got.HaltKind != orchestrator.HaltInfra || got.HaltCategory != orchestrator.HaltSetup || got.LastStage != tc.stage {
				t.Errorf("halt = %+v, want infra/setup at %s", halted(got), tc.stage)
			}
			if got.Attempt != 1 {
				t.Errorf("Attempt = %d, want 1: a setup failure spends nothing", got.Attempt)
			}
		})
	}
}

func TestEnginePrerequisiteSetupFailure(t *testing.T) {
	t.Parallel()

	t.Run("StartNew when the prerequisite check itself cannot be prepared halts as setup before provisioning", func(t *testing.T) {
		t.Parallel()
		eng := &orchestrator.Engine{
			Store:         newMemStore(),
			Workspace:     &stubWorkspace{},
			Verifier:      &stubVerifier{},
			Agents:        &stubAgents{},
			Prerequisites: failingChecker{err: fmt.Errorf("resolve home: %w", orchestrator.ErrSetupFailed)},
		}
		got, err := eng.StartNew(t.Context(), validTestConfig(), validTestTask("prereq-setup"))
		if err != nil {
			t.Fatal(err)
		}
		if got.HaltCategory != orchestrator.HaltSetup || got.LastStage != orchestrator.StatusQueued {
			t.Errorf("halt = %+v, want setup at queued", halted(got))
		}
	})
}

func TestEngineRefusedEdits(t *testing.T) {
	t.Parallel()

	refused := orchestrator.TurnOutput{Refused: []string{"Write /wt/.mcp.json"}}

	t.Run("StartNew when the writer changed nothing and its CLI refused an edit halts as infrastructure and can resume", func(t *testing.T) {
		t.Parallel()
		eng := &orchestrator.Engine{
			Store:     newMemStore(),
			Workspace: &stubWorkspace{noChange: map[int]bool{1: true}},
			Verifier:  &stubVerifier{},
			Agents:    &stubAgents{writerOutputs: []orchestrator.TurnOutput{refused}},
		}
		got, err := eng.StartNew(t.Context(), validTestConfig(), validTestTask("refused"))
		if err != nil {
			t.Fatal(err)
		}
		if got.HaltKind != orchestrator.HaltInfra || got.HaltCategory != orchestrator.HaltRefused {
			t.Errorf("halt = %+v, want infra/edit_refused", halted(got))
		}
		if !strings.Contains(got.HaltReason, "Write /wt/.mcp.json") {
			t.Errorf("HaltReason = %q, want the refused edit named", got.HaltReason)
		}
		if err := eng.PrepareResume(&got); errors.Is(err, orchestrator.ErrResumeRefused) || err != nil {
			t.Errorf("PrepareResume() err = %v, want nil", err)
		}
	})

	t.Run("StartNew when the writer had an edit refused but still changed something goes on to verify and review", func(t *testing.T) {
		t.Parallel()
		got := startEvidenceRun(t, &stubVerifier{}, &stubAgents{
			writerOutputs: []orchestrator.TurnOutput{refused},
			reviewOutputs: []string{`{"verdict":"approve","access":"sufficient","findings":[],"not_checked":[]}`},
		})
		if got.Status != orchestrator.StatusNeedsHuman {
			t.Errorf("Status = %q (%+v), want needs_human", got.Status, halted(got))
		}
	})
}

type failingChecker struct{ err error }

func (c failingChecker) CheckPrerequisites(context.Context, orchestrator.TurnRole, orchestrator.AgentPin, bool) (orchestrator.PrerequisiteReport, error) {
	return orchestrator.PrerequisiteReport{}, c.err
}
