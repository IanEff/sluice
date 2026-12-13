package orchestrator

import "errors"

var ErrInvalidVerdict = errors.New("invalid or missing reviewer verdict")

type VerdictDecision string

const (
	VerdictApprove VerdictDecision = "approve"
	VerdictRevise  VerdictDecision = "revise"
)

type Finding struct {
	Path     string `json:"path"`
	Line     int    `json:"line"`
	Quote    string `json:"quote"`
	Claim    string `json:"claim"`
	Blocking bool   `json:"blocking"`
}

type RawReview struct {
	Verdict    VerdictDecision `json:"verdict"`
	Findings   []Finding       `json:"findings"`
	NotChecked []string        `json:"not_checked"`
}

func ParseReviewVerdict(stdout string) (RawReview, error)