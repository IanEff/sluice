package orchestrator_test

import (
	"context"
	"errors"
	"testing"
	"testing/fstest"

	"github.com/ianeff/sluice/internal/orchestrator"
)

// stubPrerequisites fails for the roles in failing and reports a fixed
// version for the others.
type stubPrerequisites struct {
	failing map[orchestrator.TurnRole]error
	roles   []orchestrator.TurnRole
}

func (s *stubPrerequisites) CheckPrerequisites(_ context.Context, role orchestrator.TurnRole, _ orchestrator.AgentPin, _ bool) (orchestrator.PrerequisiteReport, error) {
	s.roles = append(s.roles, role)
	if err := s.failing[role]; err != nil {
		return orchestrator.PrerequisiteReport{}, err
	}
	return orchestrator.PrerequisiteReport{Binary: "/bin/" + string(role), Version: "v1"}, nil
}

func baselineEngine(prereq orchestrator.PrerequisiteChecker, agents *stubAgents, verifier *stubVerifier) *orchestrator.Engine {
	return &orchestrator.Engine{
		Store:         newMemStore(),
		Workspace:     &stubWorkspace{files: fstest.MapFS{"AGENTS.md": {Data: []byte("# Rules\n")}}},
		Verifier:      verifier,
		Agents:        agents,
		Prerequisites: prereq,
	}
}

func redBase() orchestrator.VerifyResult {
	return orchestrator.VerifyResult{Commands: []orchestrator.CommandResult{{Argv: []string{"go", "test"}, ExitCode: 1}}}
}

func TestEnginePreflight(t *testing.T) {
	t.Parallel()

	t.Run("StartNew when the reviewer's agent is missing halts before provisioning and before the writer", func(t *testing.T) {
		t.Parallel()
		prereq := &stubPrerequisites{failing: map[orchestrator.TurnRole]error{orchestrator.RoleReviewer: errors.New("no login")}}
		agents := &stubAgents{}
		got, err := baselineEngine(prereq, agents, &stubVerifier{}).StartNew(t.Context(), validTestConfig(), validTestTask("preflight"))
		if err != nil {
			t.Fatalf("StartNew() unexpected err: %v", err)
		}
		if got.Status != orchestrator.StatusHalted || got.LastStage != orchestrator.StatusQueued ||
			got.HaltKind != orchestrator.HaltInfra || got.HaltCategory != orchestrator.HaltPrerequisite {
			t.Errorf("run = %s/%s/%s/%s, want halted at queued as an infra prerequisite", got.Status, got.LastStage, got.HaltKind, got.HaltCategory)
		}
		if got.WorktreeDir != "" || agents.writerCalls != 0 {
			t.Errorf("WorktreeDir = %q, writer calls = %d, want nothing provisioned and no paid turn", got.WorktreeDir, agents.writerCalls)
		}
	})

	t.Run("StartNew when both roles pass records what was found for each", func(t *testing.T) {
		t.Parallel()
		agents := &stubAgents{reviewOutputs: []string{approve}}
		got, err := baselineEngine(&stubPrerequisites{}, agents, &stubVerifier{}).StartNew(t.Context(), validTestConfig(), validTestTask("preflight-ok"))
		if err != nil {
			t.Fatalf("StartNew() unexpected err: %v", err)
		}
		if len(got.Preflight) != 2 || got.Preflight[0].Role != orchestrator.RoleWriter || got.Preflight[1].Version != "v1" {
			t.Errorf("Preflight = %+v, want a record for the writer and the reviewer", got.Preflight)
		}
	})
}

func TestEngineBaseline(t *testing.T) {
	t.Parallel()

	t.Run("StartNew when the unmodified base is red halts before the writer without spending an attempt", func(t *testing.T) {
		t.Parallel()
		agents := &stubAgents{}
		verifier := &stubVerifier{baselines: []orchestrator.VerifyResult{redBase()}}
		got, err := baselineEngine(nil, agents, verifier).StartNew(t.Context(), validTestConfig(), validTestTask("red-base"))
		if err != nil {
			t.Fatalf("StartNew() unexpected err: %v", err)
		}
		if got.Status != orchestrator.StatusHalted || got.LastStage != orchestrator.StatusBaselining ||
			got.HaltKind != orchestrator.HaltInfra || got.HaltCategory != orchestrator.HaltBaselineRed {
			t.Errorf("run = %s/%s/%s/%s, want halted at baselining as an infra baseline_red", got.Status, got.LastStage, got.HaltKind, got.HaltCategory)
		}
		if agents.writerCalls != 0 || len(got.Attempts) != 0 || got.Attempt != 1 {
			t.Errorf("writer calls = %d, attempts = %d, attempt = %d, want none spent", agents.writerCalls, len(got.Attempts), got.Attempt)
		}
		if got.Baseline == nil || got.Baseline.Verify.Green || got.Baseline.SHA != "base-sha" {
			t.Errorf("Baseline = %+v, want the red result recorded on base-sha", got.Baseline)
		}
	})

	t.Run("StartNew when the task allows a red base proceeds and keeps the baseline apart from the attempts", func(t *testing.T) {
		t.Parallel()
		agents := &stubAgents{reviewOutputs: []string{approve}}
		verifier := &stubVerifier{baselines: []orchestrator.VerifyResult{redBase()}}
		task := validTestTask("red-allowed")
		task.AllowRedBase = true
		got, err := baselineEngine(nil, agents, verifier).StartNew(t.Context(), validTestConfig(), task)
		if err != nil {
			t.Fatalf("StartNew() unexpected err: %v", err)
		}
		if got.Status != orchestrator.StatusNeedsHuman {
			t.Fatalf("Status = %q, want needs_human", got.Status)
		}
		if got.Baseline == nil || got.Baseline.Verify.Green || len(got.Attempts) != 1 || got.Attempts[0].Verify == nil {
			t.Errorf("Baseline = %+v, attempts = %d, want a red baseline and one attempt with its own verify result", got.Baseline, len(got.Attempts))
		}
		if len(verifier.baselineSpecs) != 1 || len(verifier.specs) != 1 {
			t.Errorf("baseline runs = %d, candidate runs = %d, want 1 and 1", len(verifier.baselineSpecs), len(verifier.specs))
		}
	})

	t.Run("StartNew when the checks cannot run on the base halts without spending an attempt, and resume reruns the baseline", func(t *testing.T) {
		t.Parallel()
		agents := &stubAgents{reviewOutputs: []string{approve}}
		verifier := &stubVerifier{
			baselines:   []orchestrator.VerifyResult{{Commands: []orchestrator.CommandResult{{Argv: []string{"go", "test"}, ExitCode: -1}}}},
			baselineErr: errors.New("sandbox wrapper exited before starting the command"),
		}
		eng := baselineEngine(nil, agents, verifier)
		halted, err := eng.StartNew(t.Context(), validTestConfig(), validTestTask("no-base"))
		if err != nil {
			t.Fatalf("StartNew() unexpected err: %v", err)
		}
		if halted.HaltCategory != orchestrator.HaltBaselineNone || halted.LastStage != orchestrator.StatusBaselining ||
			agents.writerCalls != 0 || len(halted.Attempts) != 0 {
			t.Fatalf("run = %s at %s, writer calls = %d, attempts = %d, want baseline_none at baselining with nothing spent",
				halted.HaltCategory, halted.LastStage, agents.writerCalls, len(halted.Attempts))
		}

		verifier.baselineErr, verifier.baselines = nil, nil // the environment is fixed
		if err := eng.PrepareResume(&halted); err != nil {
			t.Fatalf("PrepareResume() unexpected err: %v", err)
		}
		done, err := eng.RunUntilStop(t.Context(), halted)
		if err != nil || done.Status != orchestrator.StatusNeedsHuman {
			t.Fatalf("resumed run = %s (err %v), want needs_human", done.Status, err)
		}
		if len(verifier.baselineSpecs) != 2 {
			t.Errorf("baseline runs = %d, want the baseline rerun on resume", len(verifier.baselineSpecs))
		}
	})

	t.Run("StartNew when the base is green and the candidate then fails repairs normally", func(t *testing.T) {
		t.Parallel()
		agents := &stubAgents{reviewOutputs: []string{approve}}
		verifier := &stubVerifier{results: []orchestrator.VerifyResult{red(1)}}
		got, err := baselineEngine(nil, agents, verifier).StartNew(t.Context(), validTestConfig(), validTestTask("green-then-red"))
		if err != nil {
			t.Fatalf("StartNew() unexpected err: %v", err)
		}
		if got.Status != orchestrator.StatusNeedsHuman || got.Attempt != 2 || got.Baseline == nil || !got.Baseline.Verify.Green {
			t.Errorf("run = %s attempt %d baseline %+v, want needs_human on attempt 2 after a green baseline", got.Status, got.Attempt, got.Baseline)
		}
	})
}
