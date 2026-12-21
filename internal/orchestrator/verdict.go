package orchestrator

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

var ErrInvalidVerdict = errors.New("invalid or missing reviewer verdict")

type VerdictDecision string

const (
	VerdictApprove VerdictDecision = "approve"
	VerdictRevise  VerdictDecision = "revise"
)

// Access is the reviewer's own statement of whether it could see what it
// needed to judge the change: the whole diff and the callers involved.
type Access string

const (
	AccessSufficient Access = "sufficient"
	// AccessInsufficient voids the verdict: [Engine] halts the run as
	// [HaltInconclusive] whatever the [VerdictDecision].
	AccessInsufficient Access = "insufficient"
)

type Finding struct {
	Path     string `json:"path"`
	Line     int    `json:"line"`
	Quote    string `json:"quote"`
	Claim    string `json:"claim"`
	Blocking bool   `json:"blocking"`
}

type RawReview struct {
	Verdict VerdictDecision `json:"verdict"`
	// Access is required; a verdict without it is invalid.
	Access   Access    `json:"access"`
	Findings []Finding `json:"findings"`
	// NotChecked is the reviewer's free-text list of gaps. It is reported and
	// never decides anything.
	NotChecked []string `json:"not_checked"`
}

func ParseReviewVerdict(stdout string) (RawReview, error) {
	payload, err := extractVerdictJSON(stdout)
	if err != nil {
		return RawReview{}, err
	}

	var raw RawReview
	dec := json.NewDecoder(strings.NewReader(payload))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return RawReview{}, fmt.Errorf("%w: decode json: %w", ErrInvalidVerdict, err)
	}

	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return RawReview{}, fmt.Errorf("%w: trailing content after json object", ErrInvalidVerdict)
	}

	if err := validateRawReview(raw); err != nil {
		return RawReview{}, fmt.Errorf("%w: %w", ErrInvalidVerdict, err)
	}
	return raw, nil
}

func extractVerdictJSON(stdout string) (string, error) {
	trimmed := strings.TrimSpace(stdout)
	if trimmed == "" {
		return "", fmt.Errorf("%w: empty reviewer output", ErrInvalidVerdict)
	}
	if strings.HasPrefix(trimmed, "{") {
		return trimmed, nil
	}

	const fence = "```json"
	start := strings.LastIndex(trimmed, fence)
	if start < 0 {
		return "", fmt.Errorf("%w: missing json verdict", ErrInvalidVerdict)
	}
	rest := trimmed[start+len(fence):]
	nl := strings.IndexByte(rest, '\n')
	if nl < 0 || strings.TrimSpace(rest[:nl]) != "" {
		return "", fmt.Errorf("%w: malformed json fence", ErrInvalidVerdict)
	}
	rest = rest[nl+1:]

	end := strings.Index(rest, "```")
	if end < 0 {
		return "", fmt.Errorf("%w: unclosed json fence", ErrInvalidVerdict)
	}
	body := strings.TrimSpace(rest[:end])
	if body == "" {
		return "", fmt.Errorf("%w: empty json fence", ErrInvalidVerdict)
	}
	return body, nil
}

func validateRawReview(raw RawReview) error {
	if raw.Verdict != VerdictApprove && raw.Verdict != VerdictRevise {
		return fmt.Errorf("unknown verdict %q", raw.Verdict)
	}
	if raw.Access != AccessSufficient && raw.Access != AccessInsufficient {
		return fmt.Errorf("access must be %q or %q, got %q", AccessSufficient, AccessInsufficient, raw.Access)
	}

	blocking := 0
	for i, f := range raw.Findings {
		if strings.TrimSpace(f.Path) == "" {
			return fmt.Errorf("finding %d: empty path", i)
		}
		if f.Line < 1 {
			return fmt.Errorf("finding %d: line must be >= 1", i)
		}
		if strings.TrimSpace(f.Quote) == "" {
			return fmt.Errorf("finding %d: empty quote", i)
		}
		if strings.TrimSpace(f.Claim) == "" {
			return fmt.Errorf("finding %d: empty claim", i)
		}
		if f.Blocking {
			blocking++
		}
	}

	// A reviewer that could not see enough owes no consistent verdict.
	if raw.Access == AccessInsufficient {
		return nil
	}
	if raw.Verdict == VerdictApprove && blocking > 0 {
		return errors.New("approve verdict cannot contain blocking findings")
	}
	if raw.Verdict == VerdictRevise && blocking == 0 {
		return errors.New("revise verdict must contain at least one blocking finding")
	}
	return nil
}
