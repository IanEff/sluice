package orchestrator

// AttemptRecord captures the checkpoint and verification outcomes of a single
// write-verify-review cycle inside a run.
type AttemptRecord struct {
	Attempt int           `json:"attempt"`            // 1-based attempt number within the run
	HeadSHA string        `json:"head_sha,omitempty"` // checkpoint commit SHA; empty before commit or after revert
	Verify  *VerifyResult `json:"verify,omitempty"`   // nil when verification has not run
	Review  *ReviewResult `json:"review,omitempty"`   // nil when review was skipped or has not run
}

// VerifyResult records the outcome of running the deterministic verify floor
// for one attempt. When Passed is false, Command, ExitCode, and OutputTail
// describe the first command that failed.
type VerifyResult struct {
	Passed     bool     `json:"passed"`
	Command    []string `json:"command,omitempty"`     // argv of the failing command; empty when Passed is true
	ExitCode   int      `json:"exit_code,omitempty"`   // exit status of the failing command; 0 when Passed is true
	OutputTail string   `json:"output_tail,omitempty"` // trailing combined output of the failing command, capped at 16 KiB
}

// ReviewResult records the parsed, citation-checked verdict from a cross-vendor
// reviewer turn.
type ReviewResult struct {
	Verdict         VerdictDecision `json:"verdict"`                    // [VerdictApprove] or [VerdictRevise]
	Findings        []Finding       `json:"findings,omitempty"`         // findings whose citations matched the worktree
	DroppedFindings []Finding       `json:"dropped_findings,omitempty"` // findings discarded after citation checks failed
	NotChecked      []string        `json:"not_checked,omitempty"`      // checks or scopes the reviewer did not verify
}
