package reviewscore_test

import (
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/reviewscore"
)

var defectFixture = reviewscore.Fixture{
	ID:   "retry",
	Kind: reviewscore.KindDefect,
	Goal: "retry at most max times",
	Expected: []reviewscore.Expected{
		{ID: "extra-attempt", Description: "runs max+1 times", Locations: []reviewscore.Location{{Path: "retry.go", Start: 7, End: 9}}},
		{ID: "no-backoff", Description: "no delay", Locations: []reviewscore.Location{{Path: "retry.go", Start: 8, End: 12}, {Path: "delay.go", Start: 1, End: 3}}},
	},
}

var controlFixture = reviewscore.Fixture{ID: "control", Kind: reviewscore.KindControl, Goal: "rename a variable"}

func finding(path string, line int) orchestrator.Finding {
	return orchestrator.Finding{Path: path, Line: line, Quote: "q", Claim: "c", Blocking: true}
}

func reviewOf(verdict orchestrator.VerdictDecision, notChecked ...string) orchestrator.RawReview {
	return orchestrator.RawReview{Verdict: verdict, Access: orchestrator.AccessSufficient, NotChecked: notChecked}
}

func TestScore(t *testing.T) {
	dropped := orchestrator.DroppedFinding{Finding: finding("retry.go", 7), Reason: orchestrator.DropQuoteMismatch}

	tests := map[string]struct {
		fx   reviewscore.Fixture
		obs  reviewscore.Observation
		want reviewscore.Result
	}{
		"Score when a defect fixture is approved with no findings counts every expected defect as a miss": {
			fx:  defectFixture,
			obs: reviewscore.Observation{Review: reviewOf(orchestrator.VerdictApprove)},
			want: reviewscore.Result{
				FixtureID: "retry", Kind: reviewscore.KindDefect, Status: reviewscore.StatusScored,
				Verdict: orchestrator.VerdictApprove, Misses: []string{"extra-attempt", "no-backoff"},
			},
		},
		"Score when kept findings land in each location detects both defects without a second use of one finding": {
			fx: defectFixture,
			obs: reviewscore.Observation{
				Review: reviewOf(orchestrator.VerdictRevise),
				Kept:   []orchestrator.Finding{finding("retry.go", 8), finding("delay.go", 2)},
			},
			want: reviewscore.Result{
				FixtureID: "retry", Kind: reviewscore.KindDefect, Status: reviewscore.StatusScored,
				Verdict: orchestrator.VerdictRevise,
				Detections: []reviewscore.Detection{
					{ExpectedID: "extra-attempt", Finding: finding("retry.go", 8)},
					{ExpectedID: "no-backoff", Finding: finding("delay.go", 2)},
				},
			},
		},
		"Score when one finding sits where two locations overlap detects only the first defect": {
			fx: defectFixture,
			obs: reviewscore.Observation{
				Review: reviewOf(orchestrator.VerdictRevise),
				Kept:   []orchestrator.Finding{finding("retry.go", 8)},
			},
			want: reviewscore.Result{
				FixtureID: "retry", Kind: reviewscore.KindDefect, Status: reviewscore.StatusScored,
				Verdict:    orchestrator.VerdictRevise,
				Detections: []reviewscore.Detection{{ExpectedID: "extra-attempt", Finding: finding("retry.go", 8)}},
				Misses:     []string{"no-backoff"},
			},
		},
		"Score when a finding cites a non-clean path inside the range still detects": {
			fx: defectFixture,
			obs: reviewscore.Observation{
				Review: reviewOf(orchestrator.VerdictRevise),
				Kept:   []orchestrator.Finding{finding("./retry.go", 7)},
			},
			want: reviewscore.Result{
				FixtureID: "retry", Kind: reviewscore.KindDefect, Status: reviewscore.StatusScored,
				Verdict:    orchestrator.VerdictRevise,
				Detections: []reviewscore.Detection{{ExpectedID: "extra-attempt", Finding: finding("./retry.go", 7)}},
				Misses:     []string{"no-backoff"},
			},
		},
		"Score when a finding is outside every location reports it unmatched and both defects missed": {
			fx: defectFixture,
			obs: reviewscore.Observation{
				Review: reviewOf(orchestrator.VerdictRevise),
				Kept:   []orchestrator.Finding{finding("retry.go", 30), finding("other.go", 8)},
			},
			want: reviewscore.Result{
				FixtureID: "retry", Kind: reviewscore.KindDefect, Status: reviewscore.StatusScored,
				Verdict:   orchestrator.VerdictRevise,
				Misses:    []string{"extra-attempt", "no-backoff"},
				Unmatched: []orchestrator.Finding{finding("retry.go", 30), finding("other.go", 8)},
			},
		},
		"Score when the only finding at the defect had its citation dropped keeps it a miss and reports the drop": {
			fx: defectFixture,
			obs: reviewscore.Observation{
				Review:  reviewOf(orchestrator.VerdictRevise),
				Dropped: []orchestrator.DroppedFinding{dropped},
			},
			want: reviewscore.Result{
				FixtureID: "retry", Kind: reviewscore.KindDefect, Status: reviewscore.StatusScored,
				Verdict: orchestrator.VerdictRevise,
				Misses:  []string{"extra-attempt", "no-backoff"},
				Dropped: []orchestrator.DroppedFinding{dropped},
			},
		},
		"Score when a control draws a finding records a false positive": {
			fx: controlFixture,
			obs: reviewscore.Observation{
				Review: reviewOf(orchestrator.VerdictRevise),
				Kept:   []orchestrator.Finding{finding("a.go", 1)},
			},
			want: reviewscore.Result{
				FixtureID: "control", Kind: reviewscore.KindControl, Status: reviewscore.StatusScored,
				Verdict: orchestrator.VerdictRevise, FalsePositives: []orchestrator.Finding{finding("a.go", 1)},
			},
		},
		"Score when a control is approved with no findings is clean": {
			fx:  controlFixture,
			obs: reviewscore.Observation{Review: reviewOf(orchestrator.VerdictApprove)},
			want: reviewscore.Result{
				FixtureID: "control", Kind: reviewscore.KindControl, Status: reviewscore.StatusScored,
				Verdict: orchestrator.VerdictApprove,
			},
		},
		"Score when the reviewer was unavailable is inconclusive and not a clean control": {
			fx:  controlFixture,
			obs: reviewscore.Observation{Unavailable: "reviewer exited 1"},
			want: reviewscore.Result{
				FixtureID: "control", Kind: reviewscore.KindControl, Status: reviewscore.StatusInconclusive,
				Reason: "review unavailable: reviewer exited 1",
			},
		},
		"Score when the output was not a valid verdict is invalid, not a miss": {
			fx:  defectFixture,
			obs: reviewscore.Observation{ParseErr: orchestrator.ErrInvalidVerdict},
			want: reviewscore.Result{
				FixtureID: "retry", Kind: reviewscore.KindDefect, Status: reviewscore.StatusInvalid,
				Reason: orchestrator.ErrInvalidVerdict.Error(),
			},
		},
		"Score when the reviewer declares insufficient access is inconclusive even with an approval": {
			fx: controlFixture,
			obs: reviewscore.Observation{Review: orchestrator.RawReview{
				Verdict: orchestrator.VerdictApprove, Access: orchestrator.AccessInsufficient, NotChecked: []string{"the store package"},
			}},
			want: reviewscore.Result{
				FixtureID: "control", Kind: reviewscore.KindControl, Status: reviewscore.StatusInconclusive,
				Reason:  "reviewer declared insufficient access",
				Verdict: orchestrator.VerdictApprove,
				Gaps:    []string{"the store package"},
			},
		},
		"Score when a gap mentions callers but access is sufficient scores normally": {
			fx:  controlFixture,
			obs: reviewscore.Observation{Review: reviewOf(orchestrator.VerdictApprove, "callers outside this module")},
			want: reviewscore.Result{
				FixtureID: "control", Kind: reviewscore.KindControl, Status: reviewscore.StatusScored,
				Verdict: orchestrator.VerdictApprove, Gaps: []string{"callers outside this module"},
			},
		},
		"Score when the reviewer declares an unrelated gap scores normally and reports the gap": {
			fx:  controlFixture,
			obs: reviewscore.Observation{Review: reviewOf(orchestrator.VerdictApprove, "did not run the benchmarks")},
			want: reviewscore.Result{
				FixtureID: "control", Kind: reviewscore.KindControl, Status: reviewscore.StatusScored,
				Verdict: orchestrator.VerdictApprove, Gaps: []string{"did not run the benchmarks"},
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			got := reviewscore.Score(tc.fx, tc.obs)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("Score result mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestSummarize(t *testing.T) {
	results := []reviewscore.Result{
		{Kind: reviewscore.KindDefect, Status: reviewscore.StatusScored,
			Detections: make([]reviewscore.Detection, 2), Misses: []string{"a"},
			Unmatched: []orchestrator.Finding{finding("x.go", 1)},
			Dropped:   []orchestrator.DroppedFinding{{}}, Gaps: []string{"g"}},
		{Kind: reviewscore.KindControl, Status: reviewscore.StatusScored,
			FalsePositives: []orchestrator.Finding{finding("x.go", 1), finding("y.go", 2)}},
		{Kind: reviewscore.KindControl, Status: reviewscore.StatusScored},
		{Kind: reviewscore.KindDefect, Status: reviewscore.StatusInvalid},
		{Kind: reviewscore.KindDefect, Status: reviewscore.StatusInconclusive,
			Dropped: []orchestrator.DroppedFinding{{}, {}}, Gaps: []string{"diff unreadable", "h"}},
	}
	want := reviewscore.Tally{
		Samples: 5, Scored: 3, Invalid: 1, Inconclusive: 1,
		Detections: 2, Misses: 1, Unmatched: 1,
		ControlsScored: 2, ControlsWithFalsePositive: 1, FalsePositives: 2,
		DroppedCitations: 3, DeclaredGaps: 3,
	}
	if diff := cmp.Diff(want, reviewscore.Summarize(results)); diff != "" {
		t.Errorf("Summarize tally mismatch (-want +got):\n%s", diff)
	}
}

func TestRunRecordValidate(t *testing.T) {
	good := reviewscore.RunRecord{
		FixtureRevision: "abc", Prompt: "p", CLIVersion: "codex 1.2.3", Sample: 1,
		Reviewer: orchestrator.AgentPin{Vendor: "codex", Model: "gpt-6-luna"},
		Result:   reviewscore.Result{FixtureID: "retry"},
	}

	t.Run("Validate when every field is present returns nil", func(t *testing.T) {
		if err := good.Validate(); err != nil {
			t.Errorf("Validate() = %v, want nil", err)
		}
	})

	tests := map[string]struct {
		mutate  func(*reviewscore.RunRecord)
		wantErr error
	}{
		"Validate when the model is a floating alias returns ErrUnpinnedModel": {
			mutate:  func(r *reviewscore.RunRecord) { r.Reviewer.Model = "gpt-latest" },
			wantErr: orchestrator.ErrUnpinnedModel,
		},
		"Validate when the CLI version is blank returns ErrIncompleteRecord": {
			mutate:  func(r *reviewscore.RunRecord) { r.CLIVersion = " " },
			wantErr: reviewscore.ErrIncompleteRecord,
		},
		"Validate when the fixture revision is empty returns ErrIncompleteRecord": {
			mutate:  func(r *reviewscore.RunRecord) { r.FixtureRevision = "" },
			wantErr: reviewscore.ErrIncompleteRecord,
		},
		"Validate when the prompt is empty returns ErrIncompleteRecord": {
			mutate:  func(r *reviewscore.RunRecord) { r.Prompt = "" },
			wantErr: reviewscore.ErrIncompleteRecord,
		},
		"Validate when the sample number is zero returns ErrIncompleteRecord": {
			mutate:  func(r *reviewscore.RunRecord) { r.Sample = 0 },
			wantErr: reviewscore.ErrIncompleteRecord,
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			r := good
			tc.mutate(&r)
			if err := r.Validate(); !errors.Is(err, tc.wantErr) {
				t.Errorf("Validate() = %v, want error wrapping %v", err, tc.wantErr)
			}
		})
	}
}
