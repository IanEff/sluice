package reviewscore

import (
	"path"
	"slices"
	"strings"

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
	// StatusInconclusive means the review did not run, or declared a gap in
	// essential access. It is never a clean result.
	StatusInconclusive Status = "inconclusive"
)

// Policy decides which declared gaps void a review.
type Policy struct {
	// EssentialGapMarkers are lowercase substrings; a declared gap that
	// contains one means the reviewer lacked access it needed, and the
	// result is [StatusInconclusive].
	EssentialGapMarkers []string
}

// DefaultPolicy treats a gap that mentions the diff or callers as essential,
// since a reviewer that could not read either cannot catch wiring defects.
func DefaultPolicy() Policy {
	return Policy{EssentialGapMarkers: []string{"diff", "caller"}}
}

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
// [Observation.Unavailable] set, an essential declared gap under p, or an
// invalid response never yields detections, misses or false positives; the
// statuses [StatusInconclusive] and [StatusInvalid] keep them out of every
// rate. A finding detects an expected defect when its path and line fall in
// one of the defect's locations; wording is not compared, and one finding
// detects at most one defect. Dropped findings never detect anything.
func Score(fx Fixture, obs Observation, p Policy) Result {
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

	if gap, ok := essentialGap(obs.Review.NotChecked, p); ok {
		res.Status = StatusInconclusive
		res.Reason = "declared gap in essential access: " + gap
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

func essentialGap(gaps []string, p Policy) (string, bool) {
	for _, g := range gaps {
		lower := strings.ToLower(g)
		for _, m := range p.EssentialGapMarkers {
			if strings.Contains(lower, m) {
				return g, true
			}
		}
	}
	return "", false
}

func locatesAny(locs []Location, f orchestrator.Finding) bool {
	fp := path.Clean(f.Path)
	return slices.ContainsFunc(locs, func(l Location) bool {
		return l.Path == fp && f.Line >= l.Start && f.Line <= l.End
	})
}
