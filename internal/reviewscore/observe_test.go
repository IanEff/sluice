package reviewscore_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/reviewscore"
)

// scriptedChecker keeps findings whose line is odd and drops the rest.
type scriptedChecker struct{ err error }

func (c scriptedChecker) VerifyFindings(_ context.Context, _ string, raw []orchestrator.Finding) ([]orchestrator.Finding, []orchestrator.DroppedFinding, error) {
	if c.err != nil {
		return nil, nil, c.err
	}
	var kept []orchestrator.Finding
	var dropped []orchestrator.DroppedFinding
	for _, f := range raw {
		if f.Line%2 == 1 {
			kept = append(kept, f)
		} else {
			dropped = append(dropped, orchestrator.DroppedFinding{Finding: f, Reason: orchestrator.DropLineOOB})
		}
	}
	return kept, dropped, nil
}

const reviseJSON = `{"verdict":"revise","access":"sufficient","findings":[` +
	`{"path":"a.go","line":3,"quote":"q","claim":"c","blocking":true},` +
	`{"path":"b.go","line":4,"quote":"q","claim":"c","blocking":false}],` +
	`"not_checked":["benchmarks"]}`

func TestObserve(t *testing.T) {
	kept := orchestrator.Finding{Path: "a.go", Line: 3, Quote: "q", Claim: "c", Blocking: true}
	drop := orchestrator.Finding{Path: "b.go", Line: 4, Quote: "q", Claim: "c"}

	tests := map[string]struct {
		out    orchestrator.TurnOutput
		runErr error
		want   reviewscore.Observation
	}{
		"Observe when the verdict is valid splits kept and dropped citations": {
			out: orchestrator.TurnOutput{Stdout: reviseJSON},
			want: reviewscore.Observation{
				Review: orchestrator.RawReview{
					Verdict: orchestrator.VerdictRevise, Access: orchestrator.AccessSufficient, Findings: []orchestrator.Finding{kept, drop}, NotChecked: []string{"benchmarks"},
				},
				Kept:    []orchestrator.Finding{kept},
				Dropped: []orchestrator.DroppedFinding{{Finding: drop, Reason: orchestrator.DropLineOOB}},
			},
		},
		"Observe when the run failed records the review as unavailable": {
			runErr: orchestrator.ErrTurnTimedOut,
			want:   reviewscore.Observation{Unavailable: orchestrator.ErrTurnTimedOut.Error()},
		},
		"Observe when the reviewer exits non-zero records the review as unavailable": {
			out:  orchestrator.TurnOutput{ExitCode: 3, Stdout: reviseJSON},
			want: reviewscore.Observation{Unavailable: "reviewer exited 3"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			got, err := reviewscore.Observe(t.Context(), scriptedChecker{}, "/wt", tc.out, tc.runErr)
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("Observe result mismatch (-want +got):\n%s", diff)
			}
		})
	}

	t.Run("Observe when stdout is not a verdict sets ParseErr wrapping ErrInvalidVerdict", func(t *testing.T) {
		got, err := reviewscore.Observe(t.Context(), scriptedChecker{}, "/wt", orchestrator.TurnOutput{Stdout: "looks fine to me"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !errors.Is(got.ParseErr, orchestrator.ErrInvalidVerdict) {
			t.Errorf("ParseErr = %v, want error wrapping ErrInvalidVerdict", got.ParseErr)
		}
	})
}

func TestObserveCitationCheckFailure(t *testing.T) {
	sentinel := errors.New("git exploded")
	_, err := reviewscore.Observe(t.Context(), scriptedChecker{err: sentinel}, "/wt", orchestrator.TurnOutput{Stdout: reviseJSON}, nil)
	if !errors.Is(err, sentinel) {
		t.Errorf("Observe error = %v, want error wrapping the checker's error", err)
	}
}
