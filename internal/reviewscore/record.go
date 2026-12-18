package reviewscore

import (
	"errors"
	"fmt"
	"strings"

	"github.com/ianeff/sluice/internal/orchestrator"
)

// Tally sums results with each measure kept separate. Invalid and
// inconclusive samples are counted but contribute to no detection, miss or
// false-positive figure.
type Tally struct {
	// Samples is the number of results tallied.
	Samples int
	// Scored, Invalid and Inconclusive count results by [Status].
	Scored, Invalid, Inconclusive int
	// Detections and Misses count expected defects across scored defect fixtures.
	Detections, Misses int
	// ControlsScored counts scored controls; ControlsWithFalsePositive how many drew a finding.
	ControlsScored, ControlsWithFalsePositive int
	// FalsePositives counts kept findings on scored controls.
	FalsePositives int
	// Unmatched counts kept findings on scored defect fixtures that located no expected defect.
	Unmatched int
	// DroppedCitations counts findings whose citation failed verification, in every status.
	DroppedCitations int
	// DeclaredGaps counts not_checked entries, in every status that parsed.
	DeclaredGaps int
}

// Summarize returns the [Tally] of results.
func Summarize(results []Result) Tally {
	var t Tally
	for _, r := range results {
		t.Samples++
		t.DroppedCitations += len(r.Dropped)
		t.DeclaredGaps += len(r.Gaps)
		switch r.Status {
		case StatusInvalid:
			t.Invalid++
		case StatusInconclusive:
			t.Inconclusive++
		case StatusScored:
			t.Scored++
			t.Detections += len(r.Detections)
			t.Misses += len(r.Misses)
			t.Unmatched += len(r.Unmatched)
			if r.Kind == KindControl {
				t.ControlsScored++
				t.FalsePositives += len(r.FalsePositives)
				if len(r.FalsePositives) > 0 {
					t.ControlsWithFalsePositive++
				}
			}
		}
	}
	return t
}

// RunRecord is the evidence a live run must keep so two runs can be
// compared: what was reviewed, what was asked, who answered, and the score.
type RunRecord struct {
	// FixtureRevision is [Revision] of the fixture reviewed.
	FixtureRevision string `json:"fixture_revision"`
	// Prompt is the full reviewer prompt sent.
	Prompt string `json:"prompt"`
	// Reviewer is the pinned vendor and model.
	Reviewer orchestrator.AgentPin `json:"reviewer"`
	// CLIVersion is the vendor CLI's reported version string.
	CLIVersion string `json:"cli_version"`
	// Sample numbers repeated runs of the same fixture from 1.
	Sample int `json:"sample"`
	// Stdout is the reviewer's raw output.
	Stdout string `json:"stdout"`
	// Result is the score.
	Result Result `json:"result"`
}

// ErrIncompleteRecord is wrapped by [RunRecord.Validate] failures.
var ErrIncompleteRecord = errors.New("incomplete review run record")

// Validate reports whether r names everything needed to compare it with
// another run, including a pinned reviewer model, wrapping
// [ErrIncompleteRecord] or [orchestrator.ErrUnpinnedModel].
func (r RunRecord) Validate() error {
	if err := r.Reviewer.Validate("reviewer"); err != nil {
		return err
	}
	for name, v := range map[string]string{
		"fixture revision": r.FixtureRevision,
		"prompt":           r.Prompt,
		"cli version":      r.CLIVersion,
		"fixture id":       r.Result.FixtureID,
	} {
		if strings.TrimSpace(v) == "" {
			return fmt.Errorf("%s is empty: %w", name, ErrIncompleteRecord)
		}
	}
	if r.Sample < 1 {
		return fmt.Errorf("sample %d: %w", r.Sample, ErrIncompleteRecord)
	}
	return nil
}
