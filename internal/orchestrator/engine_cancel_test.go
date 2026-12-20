package orchestrator_test

import (
	"context"
	"errors"
	"testing"

	"github.com/ianeff/sluice/internal/orchestrator"
)

// cancelingAgents cancels the run's context during its first turn of role,
// the way an operator's Ctrl-C lands mid-turn, and returns what the turn had
// printed so far.
type cancelingAgents struct {
	stubAgents
	cancel context.CancelFunc
	role   orchestrator.TurnRole
	fired  bool
}

func (c *cancelingAgents) Invoke(ctx context.Context, spec orchestrator.TurnSpec) (orchestrator.TurnOutput, error) {
	if spec.Role == c.role && !c.fired {
		c.fired = true
		c.cancel()
		return orchestrator.TurnOutput{Stdout: "partial output"}, context.Canceled
	}
	return c.stubAgents.Invoke(ctx, spec)
}

func TestEngineCancel(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		role      orchestrator.TurnRole
		wantStage orchestrator.RunStatus
		wantFile  string
	}{
		"RunUntilStop when canceled during the writer turn saves a halted run and keeps the partial output": {
			role: orchestrator.RoleWriter, wantStage: orchestrator.StatusWriting, wantFile: "attempt-01-writer.out",
		},
		"RunUntilStop when canceled during the reviewer turn saves a halted run and keeps the partial output": {
			role: orchestrator.RoleReviewer, wantStage: orchestrator.StatusReviewing, wantFile: "attempt-01-reviewer.out",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			sink := &recordingTranscripts{}
			agents := &cancelingAgents{reviewOutputs: []string{approve}, cancel: cancel, role: tc.role}
			eng := transcriptEngine(sink, &agents.stubAgents, &stubVerifier{})
			eng.Agents = agents

			got, err := eng.StartNew(ctx, validTestConfig(), validTestTask("cancel-"+string(tc.role)))
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("StartNew() err = %v, want context.Canceled", err)
			}
			if got.Status != orchestrator.StatusHalted || got.LastStage != tc.wantStage ||
				got.HaltKind != orchestrator.HaltInfra || got.HaltCategory != orchestrator.HaltCanceled {
				t.Errorf("run = %s/%s/%s/%s, want halted at %s as infra, canceled", got.Status, got.LastStage, got.HaltKind, got.HaltCategory, tc.wantStage)
			}
			if sink.files[tc.wantFile] != "partial output" {
				t.Errorf("file %s = %q, want the output printed before the cancel", tc.wantFile, sink.files[tc.wantFile])
			}
			saved, err := eng.Store.Load(t.Context(), got.ID)
			if err != nil || saved.Status != orchestrator.StatusHalted {
				t.Fatalf("saved run = %+v (err %v), want the halted record on disk although ctx was canceled", saved.Status, err)
			}

			if err := eng.PrepareResume(&saved); err != nil {
				t.Fatalf("PrepareResume() unexpected err: %v", err)
			}
			done, err := eng.RunUntilStop(t.Context(), saved)
			if err != nil || done.Status != orchestrator.StatusNeedsHuman {
				t.Errorf("resumed run = %s (err %v), want needs_human", done.Status, err)
			}
		})
	}
}

func TestEngineRecoverInterrupted(t *testing.T) {
	t.Parallel()

	for _, status := range []orchestrator.RunStatus{orchestrator.StatusQueued, orchestrator.StatusWriting, orchestrator.StatusVerifying} {
		t.Run("RecoverInterrupted when the run is stuck in "+string(status)+" notes the loss and keeps the stage", func(t *testing.T) {
			t.Parallel()
			r := orchestrator.Run{ID: "stuck", Status: status}
			if err := (&orchestrator.Engine{}).RecoverInterrupted(&r); err != nil {
				t.Fatalf("RecoverInterrupted() unexpected err: %v", err)
			}
			if r.Status != status || len(r.PriorHalts) != 1 || r.PriorHalts[0].Category != orchestrator.HaltInterrupted || r.PriorHalts[0].Stage != status {
				t.Errorf("run = %s, PriorHalts = %+v, want the stage kept and one interrupted entry", r.Status, r.PriorHalts)
			}
		})
	}

	t.Run("RecoverInterrupted when the run is stuck in reviewing halts it until resumed again", func(t *testing.T) {
		t.Parallel()
		eng := &orchestrator.Engine{}
		r := orchestrator.Run{ID: "stuck", Status: orchestrator.StatusReviewing}
		if err := eng.RecoverInterrupted(&r); err != nil {
			t.Fatalf("RecoverInterrupted() unexpected err: %v", err)
		}
		if r.Status != orchestrator.StatusHalted || r.LastStage != orchestrator.StatusReviewing || r.HaltCategory != orchestrator.HaltInterrupted {
			t.Fatalf("run = %s at %s (%s), want halted at reviewing as interrupted", r.Status, r.LastStage, r.HaltCategory)
		}
		if err := eng.PrepareResume(&r); err != nil {
			t.Fatalf("PrepareResume() unexpected err: %v", err)
		}
		if r.Status != orchestrator.StatusReviewing || len(r.PriorHalts) != 1 {
			t.Errorf("run = %s, PriorHalts = %+v, want reviewing and one entry", r.Status, r.PriorHalts)
		}
	})

	for _, status := range []orchestrator.RunStatus{orchestrator.StatusHalted, orchestrator.StatusNeedsHuman, orchestrator.StatusLanded, orchestrator.StatusDropped} {
		t.Run("RecoverInterrupted when the run is "+string(status)+" refuses and changes nothing", func(t *testing.T) {
			t.Parallel()
			r := orchestrator.Run{ID: "settled", Status: status}
			err := (&orchestrator.Engine{}).RecoverInterrupted(&r)
			if !errors.Is(err, orchestrator.ErrResumeRefused) || len(r.PriorHalts) != 0 {
				t.Errorf("err = %v, PriorHalts = %+v, want ErrResumeRefused and no entry", err, r.PriorHalts)
			}
		})
	}
}
