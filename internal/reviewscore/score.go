package reviewscore

import (
	"path"
	"slices"

	"github.com/ianeff/sluice/internal/orchestrator"
)

// Status is how far a review got toward being scorable.
type Status string

const (
	// StatusScored means the reviewer produced a valid verdict with
	// sufficient access, so detections, misses and false positives are meaningful.
	StatusScored Status = "scored"
	// StatusInvalid means the reviewer's output did not parse as a verdict.
	// It is neither clean nor a miss.
	StatusInvalid Status = "invalid"
	// StatusInconclusive means the review did not run, or the reviewer
	// declared [orchestrator.AccessInsufficient]. It is never a clean result.
	StatusInconclusive Status = "inconclusive"
)

// Detection pairs an expected defect with the kept finding that cited an
// acceptable location for it.
type Detection struct {
	ExpectedID string
	Finding    orchestrator.Finding
}

// Result is the separately reported outcome of scoring one observation.
// Detections, Misses, FalsePositives and Unmatched are filled only when
// Status is [StatusScored]; Dropped and Gaps are filled whenever known.
type Result struct {
	FixtureID string
	Kind      Kind
	Status    Status
	// Reason explains an invalid or inconclusive status.
	Reason string
	// Verdict is the reviewer's decision when it parsed.
	Verdict orchestrator.VerdictDecision
	// Detections lists expected defects a kept finding located.
	Detections []Detection
	// Misses lists the IDs of expected defects no kept finding located.
	Misses []string
	// FalsePositives lists every kept finding on a control fixture.
	FalsePositives []orchestrator.Finding
	// Unmatched lists kept findings on a defect fixture that located no
	// expected defect. They are not judged: they may be real extra defects.
	Unmatched []orchestrator.Finding
	// Dropped lists findings whose citation failed verification.
	Dropped []orchestrator.DroppedFinding
	// Gaps lists the reviewer's declared not_checked entries.
	Gaps []string
}

// Score judges one observation against fx. An observation with
// [Observation.Unavailable] set, a verdict that did not declare
// [orchestrator.AccessSufficient], or an invalid response never yields detections, misses or false positives; the
// statuses [StatusInconclusive] and [StatusInvalid] keep them out of every
// rate. A finding detects an expected defect when its path and line fall in
// one of the defect's locations; wording is not compared, and one finding
// detects at most one defect. Dropped findings never detect anything.
func Score(fx Fixture, obs Observation) Result {
	res := Result{FixtureID: fx.ID, Kind: fx.Kind}

	switch {
	case obs.Unavailable != "":
		res.Status = StatusInconclusive
		res.Reason = "review unavailable: " + obs.Unavailable
		return res
	case obs.ParseErr != nil:
		res.Status = StatusInvalid
		res.Reason = obs.ParseErr.Error()
		return res
	}

	res.Verdict = obs.Review.Verdict
	res.Gaps = slices.Clone(obs.Review.NotChecked)
	res.Dropped = slices.Clone(obs.Dropped)

	if obs.Review.Access != orchestrator.AccessSufficient {
		res.Status = StatusInconclusive
		res.Reason = "reviewer declared insufficient access"
		return res
	}
	res.Status = StatusScored

	if fx.Kind == KindControl {
		res.FalsePositives = slices.Clone(obs.Kept)
		return res
	}

	used := make([]bool, len(obs.Kept))
	for _, ex := range fx.Expected {
		hit := -1
		for i, f := range obs.Kept {
			if !used[i] && locatesAny(ex.Locations, f) {
				hit = i
				break
			}
		}
		if hit < 0 {
			res.Misses = append(res.Misses, ex.ID)
			continue
		}
		used[hit] = true
		res.Detections = append(res.Detections, Detection{ExpectedID: ex.ID, Finding: obs.Kept[hit]})
	}
	for i, f := range obs.Kept {
		if !used[i] {
			res.Unmatched = append(res.Unmatched, f)
		}
	}
	return res
}

func locatesAny(locs []Location, f orchestrator.Finding) bool {
	fp := path.Clean(f.Path)
	return slices.ContainsFunc(locs, func(l Location) bool {
		return l.Path == fp && f.Line >= l.Start && f.Line <= l.End
	})
}
