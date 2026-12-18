package main

import (
	"testing"

	"github.com/ianeff/sluice/internal/orchestrator"
)

func TestEvidenceNote(t *testing.T) {
	t.Parallel()

	cases := map[string]struct{ evaluated, checkpoint, want string }{
		"evidenceNote when the result covers the attempt's commit names the commit": {
			"abcdef1234", "abcdef1234", " on abcdef1",
		},
		"evidenceNote when the result covers a different commit flags it stale": {
			"1111111aaa", "2222222bbb", " [STALE: covers 1111111, not this attempt's commit]",
		},
		"evidenceNote when the record never kept the commit says so": {
			"", "2222222bbb", " [commit not recorded: older record]",
		},
		"evidenceNote when the attempt has no checkpoint still names what was covered": {
			"1111111aaa", "", " on 1111111",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := evidenceNote(tc.evaluated, tc.checkpoint); got != tc.want {
				t.Errorf("evidenceNote(%q, %q) = %q, want %q", tc.evaluated, tc.checkpoint, got, tc.want)
			}
		})
	}
}

func TestVerifyWord(t *testing.T) {
	t.Parallel()

	canceled := orchestrator.CommandResult{Execution: &orchestrator.Execution{Outcome: orchestrator.ExecCanceled}}
	failed := orchestrator.CommandResult{ExitCode: 1, Execution: &orchestrator.Execution{Outcome: orchestrator.ExecExited}}

	cases := map[string]struct {
		in   orchestrator.VerifyResult
		want string
	}{
		"verifyWord when every command passed says green":                   {orchestrator.VerifyResult{Green: true}, "green"},
		"verifyWord when a command ran and failed says red":                 {orchestrator.VerifyResult{Commands: []orchestrator.CommandResult{failed}}, "red"},
		"verifyWord when a command was canceled says not finished, not red": {orchestrator.VerifyResult{Commands: []orchestrator.CommandResult{canceled}}, "not finished (canceled)"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := verifyWord(&tc.in); got != tc.want {
				t.Errorf("verifyWord() = %q, want %q", got, tc.want)
			}
		})
	}
}
