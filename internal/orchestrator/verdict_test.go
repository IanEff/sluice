package orchestrator_test

import (
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/orchestrator"
)

func TestParseReviewVerdict_Success(t *testing.T) {
	cases := map[string]struct {
		stdout string
		want   orchestrator.RawReview
	}{
		"ParseReviewVerdict when stdout is direct approve JSON returns parsed RawReview": {
			stdout: `{"verdict":"approve","access":"sufficient","findings":[],"not_checked":["live integration tests"]}`,
			want: orchestrator.RawReview{
				Verdict:    orchestrator.VerdictApprove,
				Access:     orchestrator.AccessSufficient,
				Findings:   []orchestrator.Finding{},
				NotChecked: []string{"live integration tests"},
			},
		},
		"ParseReviewVerdict when approve verdict has only non-blocking finding returns parsed RawReview": {
			stdout: `{"verdict":"approve","access":"sufficient","findings":[{"path":"internal/orchestrator/mask.go","line":12,"quote":"type FileMask struct {","claim":"Consider documenting zero value","blocking":false}],"not_checked":[]}`,
			want: orchestrator.RawReview{
				Verdict: orchestrator.VerdictApprove,
				Access:  orchestrator.AccessSufficient,
				Findings: []orchestrator.Finding{
					{
						Path:     "internal/orchestrator/mask.go",
						Line:     12,
						Quote:    "type FileMask struct {",
						Claim:    "Consider documenting zero value",
						Blocking: false,
					},
				},
				NotChecked: []string{},
			},
		},
		"ParseReviewVerdict when stdout is direct revise JSON with blocking finding returns parsed RawReview": {
			stdout: `{"verdict":"revise","access":"sufficient","findings":[{"path":"internal/orchestrator/task.go","line":80,"quote":"func (c Config) Validate() error {","claim":"Skips writer and reviewer pin checks","blocking":true}],"not_checked":[]}`,
			want: orchestrator.RawReview{
				Verdict: orchestrator.VerdictRevise,
				Access:  orchestrator.AccessSufficient,
				Findings: []orchestrator.Finding{
					{
						Path:     "internal/orchestrator/task.go",
						Line:     80,
						Quote:    "func (c Config) Validate() error {",
						Claim:    "Skips writer and reviewer pin checks",
						Blocking: true,
					},
				},
				NotChecked: []string{},
			},
		},
		"ParseReviewVerdict when stdout wraps JSON in fenced block after prose extracts verdict": {
			stdout: "Inspecting git diff and callers...\n\n```json\n{\"verdict\":\"approve\",\"access\":\"sufficient\",\"findings\":[],\"not_checked\":[]}\n```\n",
			want: orchestrator.RawReview{
				Verdict:    orchestrator.VerdictApprove,
				Access:     orchestrator.AccessSufficient,
				Findings:   []orchestrator.Finding{},
				NotChecked: []string{},
			},
		},
		"ParseReviewVerdict when stdout contains multiple fenced JSON blocks extracts the last one": {
			stdout: "Example earlier:\n```json\n{\"verdict\":\"revise\",\"access\":\"sufficient\",\"findings\":[],\"not_checked\":[]}\n```\nFinal verdict:\n```json\n{\"verdict\":\"approve\",\"access\":\"sufficient\",\"findings\":[],\"not_checked\":[\"network\"]}\n```\n",
			want: orchestrator.RawReview{
				Verdict:    orchestrator.VerdictApprove,
				Access:     orchestrator.AccessSufficient,
				Findings:   []orchestrator.Finding{},
				NotChecked: []string{"network"},
			},
		},
		"ParseReviewVerdict when approve verdict declares insufficient access returns parsed RawReview": {
			stdout: `{"verdict":"approve","access":"insufficient","findings":[],"not_checked":["callers of Add"]}`,
			want: orchestrator.RawReview{
				Verdict:    orchestrator.VerdictApprove,
				Access:     orchestrator.AccessInsufficient,
				Findings:   []orchestrator.Finding{},
				NotChecked: []string{"callers of Add"},
			},
		},
		"ParseReviewVerdict when insufficient revise verdict has no blocking finding returns parsed RawReview": {
			stdout: `{"verdict":"revise","access":"insufficient","findings":[],"not_checked":[]}`,
			want: orchestrator.RawReview{
				Verdict:    orchestrator.VerdictRevise,
				Access:     orchestrator.AccessInsufficient,
				Findings:   []orchestrator.Finding{},
				NotChecked: []string{},
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := orchestrator.ParseReviewVerdict(tc.stdout)
			if err != nil {
				t.Fatalf("ParseReviewVerdict() unexpected err: %v", err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("ParseReviewVerdict() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestParseReviewVerdict_Error(t *testing.T) {
	cases := map[string]struct {
		stdout string
	}{
		"ParseReviewVerdict when stdout is empty returns ErrInvalidVerdict": {
			stdout: "",
		},
		"ParseReviewVerdict when stdout is whitespace only returns ErrInvalidVerdict": {
			stdout: "   \n\t  ",
		},
		"ParseReviewVerdict when stdout is plain prose without JSON returns ErrInvalidVerdict": {
			stdout: "Looks good to me, ship it!",
		},
		"ParseReviewVerdict when fenced JSON block is unclosed returns ErrInvalidVerdict": {
			stdout: "Review:\n```json\n{\"verdict\":\"approve\",\"access\":\"sufficient\",\"findings\":[],\"not_checked\":[]}",
		},
		"ParseReviewVerdict when fenced JSON block is empty returns ErrInvalidVerdict": {
			stdout: "Review:\n```json\n\n```",
		},
		"ParseReviewVerdict when fence header has trailing info tag returns ErrInvalidVerdict": {
			stdout: "Review:\n```jsonl\n{\"verdict\":\"approve\",\"access\":\"sufficient\",\"findings\":[],\"not_checked\":[]}\n```",
		},
		"ParseReviewVerdict when JSON syntax is malformed returns ErrInvalidVerdict": {
			stdout: `{"verdict":"approve",`,
		},
		"ParseReviewVerdict when JSON contains unknown field returns ErrInvalidVerdict": {
			stdout: `{"verdict":"approve","access":"sufficient","findings":[],"not_checked":[],"extra":true}`,
		},
		"ParseReviewVerdict when direct JSON has trailing content returns ErrInvalidVerdict": {
			stdout: `{"verdict":"approve","access":"sufficient","findings":[],"not_checked":[]} trailing`,
		},
		"ParseReviewVerdict when verdict value is empty returns ErrInvalidVerdict": {
			stdout: `{"verdict":"","access":"sufficient","findings":[],"not_checked":[]}`,
		},
		"ParseReviewVerdict when verdict value is unknown string returns ErrInvalidVerdict": {
			stdout: `{"verdict":"lgtm","access":"sufficient","findings":[],"not_checked":[]}`,
		},
		"ParseReviewVerdict when approve verdict contains blocking finding returns ErrInvalidVerdict": {
			stdout: `{"verdict":"approve","access":"sufficient","findings":[{"path":"a.go","line":1,"quote":"x","claim":"bug","blocking":true}],"not_checked":[]}`,
		},
		"ParseReviewVerdict when revise verdict has zero findings returns ErrInvalidVerdict": {
			stdout: `{"verdict":"revise","access":"sufficient","findings":[],"not_checked":[]}`,
		},
		"ParseReviewVerdict when revise verdict has only non-blocking findings returns ErrInvalidVerdict": {
			stdout: `{"verdict":"revise","access":"sufficient","findings":[{"path":"a.go","line":1,"quote":"x","claim":"nit","blocking":false}],"not_checked":[]}`,
		},
		"ParseReviewVerdict when finding has empty path returns ErrInvalidVerdict": {
			stdout: `{"verdict":"revise","access":"sufficient","findings":[{"path":"   ","line":1,"quote":"x","claim":"bug","blocking":true}],"not_checked":[]}`,
		},
		"ParseReviewVerdict when finding has line less than 1 returns ErrInvalidVerdict": {
			stdout: `{"verdict":"revise","access":"sufficient","findings":[{"path":"a.go","line":0,"quote":"x","claim":"bug","blocking":true}],"not_checked":[]}`,
		},
		"ParseReviewVerdict when finding has empty quote returns ErrInvalidVerdict": {
			stdout: `{"verdict":"revise","access":"sufficient","findings":[{"path":"a.go","line":1,"quote":"","claim":"bug","blocking":true}],"not_checked":[]}`,
		},
		"ParseReviewVerdict when finding has empty claim returns ErrInvalidVerdict": {
			stdout: `{"verdict":"revise","access":"sufficient","findings":[{"path":"a.go","line":1,"quote":"x","claim":"  ","blocking":true}],"not_checked":[]}`,
		},
		"ParseReviewVerdict when access field is missing returns ErrInvalidVerdict": {
			stdout: `{"verdict":"approve","findings":[],"not_checked":[]}`,
		},
		"ParseReviewVerdict when access value is null returns ErrInvalidVerdict": {
			stdout: `{"verdict":"approve","access":null,"findings":[],"not_checked":[]}`,
		},
		"ParseReviewVerdict when access value is empty returns ErrInvalidVerdict": {
			stdout: `{"verdict":"approve","access":"","findings":[],"not_checked":[]}`,
		},
		"ParseReviewVerdict when access value is unknown returns ErrInvalidVerdict": {
			stdout: `{"verdict":"approve","access":"partial","findings":[],"not_checked":[]}`,
		},
		"ParseReviewVerdict when access value is not a string returns ErrInvalidVerdict": {
			stdout: `{"verdict":"approve","access":true,"findings":[],"not_checked":[]}`,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := orchestrator.ParseReviewVerdict(tc.stdout)
			if !errors.Is(err, orchestrator.ErrInvalidVerdict) {
				t.Errorf("ParseReviewVerdict() = (%+v, %v), want %v", got, err, orchestrator.ErrInvalidVerdict)
			}
		})
	}
}
