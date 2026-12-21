package orchestrator_test

import (
	"errors"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/orchestrator"
)

func TestLoadSteeringDocs_Success(t *testing.T) {
	root := fstest.MapFS{
		"AGENTS.md":        {Data: []byte("rule one\n")},
		"docs/rejected.md": {Data: []byte("no blind diff\n")},
	}

	cases := map[string]struct {
		paths       []string
		wantDocs    []orchestrator.SteeringDoc
		wantMissing []string
	}{
		"LoadSteeringDocs when all files exist returns docs and empty missing slice": {
			paths: []string{"AGENTS.md", "docs/rejected.md"},
			wantDocs: []orchestrator.SteeringDoc{
				{Path: "AGENTS.md", Content: "rule one\n"},
				{Path: "docs/rejected.md", Content: "no blind diff\n"},
			},
			wantMissing: nil,
		},
		"LoadSteeringDocs when some files are missing returns found docs and records missing paths": {
			paths: []string{"AGENTS.md", "docs/missing.md"},
			wantDocs: []orchestrator.SteeringDoc{
				{Path: "AGENTS.md", Content: "rule one\n"},
			},
			wantMissing: []string{"docs/missing.md"},
		},
		"LoadSteeringDocs when no files exist returns nil docs and all paths in missing": {
			paths:       []string{"NONE.md", "docs/nope.md"},
			wantDocs:    nil,
			wantMissing: []string{"NONE.md", "docs/nope.md"},
		},
		"LoadSteeringDocs when paths list is empty returns empty docs and missing": {
			paths:       nil,
			wantDocs:    nil,
			wantMissing: nil,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			docs, missing, err := orchestrator.LoadSteeringDocs(root, tc.paths)
			if err != nil {
				t.Fatalf("LoadSteeringDocs(%v) unexpected err: %v", tc.paths, err)
			}
			if diff := cmp.Diff(tc.wantDocs, docs); diff != "" {
				t.Errorf("LoadSteeringDocs(%v) docs mismatch (-want +got):\n%s", tc.paths, diff)
			}
			if diff := cmp.Diff(tc.wantMissing, missing); diff != "" {
				t.Errorf("LoadSteeringDocs(%v) missing mismatch (-want +got):\n%s", tc.paths, diff)
			}
		})
	}
}

func TestLoadSteeringDocs_Error(t *testing.T) {
	cases := map[string]struct {
		root    fs.FS
		paths   []string
		wantErr error
	}{
		"LoadSteeringDocs when root fs is nil returns non-nil error": {
			root:  nil,
			paths: []string{"AGENTS.md"},
		},
		"LoadSteeringDocs when path contains parent traversal returns fs.ErrInvalid": {
			root:    fstest.MapFS{"AGENTS.md": {Data: []byte("ok")}},
			paths:   []string{"../secret.md"},
			wantErr: fs.ErrInvalid,
		},
		"LoadSteeringDocs when path is absolute returns fs.ErrInvalid": {
			root:    fstest.MapFS{"AGENTS.md": {Data: []byte("ok")}},
			paths:   []string{"/etc/passwd"},
			wantErr: fs.ErrInvalid,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			docs, missing, err := orchestrator.LoadSteeringDocs(tc.root, tc.paths)
			if err == nil {
				t.Fatalf("LoadSteeringDocs(%v) = (%v, %v, nil), want error", tc.paths, docs, missing)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Errorf("LoadSteeringDocs(%v) err = %v, want %v", tc.paths, err, tc.wantErr)
			}
		})
	}
}

func TestBuildWriterPrompt(t *testing.T) {
	task := orchestrator.Task{
		ID:   "add-parser",
		Goal: "Implement strict reviewer JSON parsing.",
	}
	mask := orchestrator.WriterMask([]string{"internal/orchestrator/**"}, []string{".github/**"})
	docs := []orchestrator.SteeringDoc{
		{Path: "AGENTS.md", Content: "Pin all models explicitly."},
	}

	cases := map[string]struct {
		attempt      int
		prev         *orchestrator.AttemptRecord
		wantContains []string
		wantAbsent   []string
	}{
		"BuildWriterPrompt when attempt is 1 includes task, boundaries, steering docs and omits repair section": {
			attempt: 1,
			prev: &orchestrator.AttemptRecord{
				Number: 1,
				Verify: &orchestrator.VerifyResult{Green: false, OutputTail: "should not appear on attempt 1"},
			},
			wantContains: []string{
				"add-parser",
				"attempt 1",
				"Implement strict reviewer JSON parsing.",
				"internal/orchestrator/**",
				".github/**",
				"sluice owns git",
				"AGENTS.md",
				"Pin all models explicitly.",
			},
			wantAbsent: []string{
				"REPAIR REQUIRED",
				"should not appear on attempt 1",
			},
		},
		"BuildWriterPrompt when attempt > 1 after verify failure includes verify output tail": {
			attempt: 2,
			prev: &orchestrator.AttemptRecord{
				Number: 1,
				Verify: &orchestrator.VerifyResult{
					Green:      false,
					OutputTail: "FAIL\tinternal/orchestrator: expected ErrInvalidVerdict",
				},
			},
			wantContains: []string{
				"REPAIR REQUIRED (ATTEMPT 2)",
				"Verify failed:",
				"FAIL\tinternal/orchestrator: expected ErrInvalidVerdict",
			},
			wantAbsent: []string{
				"Reviewer findings:",
			},
		},
		"BuildWriterPrompt when attempt > 1 after review failure includes blocking findings and skips non-blocking": {
			attempt: 2,
			prev: &orchestrator.AttemptRecord{
				Number: 1,
				Verify: &orchestrator.VerifyResult{Green: true},
				Review: &orchestrator.ReviewResult{
					Decision: orchestrator.VerdictRevise,
					Kept: []orchestrator.Finding{
						{
							Path:     "internal/orchestrator/verdict.go",
							Line:     42,
							Quote:    "return raw, nil",
							Claim:    "Approves contradictory blocking findings",
							Blocking: true,
						},
						{
							Path:     "internal/orchestrator/verdict.go",
							Line:     10,
							Quote:    "// minor nit",
							Claim:    "Advisory style nit",
							Blocking: false,
						},
					},
				},
			},
			wantContains: []string{
				"REPAIR REQUIRED (ATTEMPT 2)",
				"Reviewer findings:",
				"internal/orchestrator/verdict.go:42",
				"Approves contradictory blocking findings",
				"return raw, nil",
			},
			wantAbsent: []string{
				"Verify failed:",
				"Advisory style nit",
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := orchestrator.BuildWriterPrompt(task, mask, docs, tc.attempt, tc.prev)
			for _, sub := range tc.wantContains {
				if !strings.Contains(got, sub) {
					t.Errorf("BuildWriterPrompt() missing %q\nprompt:\n%s", sub, got)
				}
			}
			for _, sub := range tc.wantAbsent {
				if strings.Contains(got, sub) {
					t.Errorf("BuildWriterPrompt() unexpectedly contained %q\nprompt:\n%s", sub, got)
				}
			}
		})
	}
}

func TestBuildReviewerPrompt(t *testing.T) {
	task := orchestrator.Task{
		ID:   "add-parser",
		Goal: "Implement strict reviewer JSON parsing.",
	}
	docs := []orchestrator.SteeringDoc{
		{Path: "AGENTS.md", Content: "Fail closed on malformed verdicts."},
	}

	got := orchestrator.BuildReviewerPrompt(task, "abc1234", "def5678", docs)

	wantContains := map[string]string{
		"BuildReviewerPrompt includes task ID":                 "add-parser",
		"BuildReviewerPrompt includes task goal":               "Implement strict reviewer JSON parsing.",
		"BuildReviewerPrompt includes git diff SHA range":      "git diff abc1234..def5678",
		"BuildReviewerPrompt states read-only boundary":        "Strictly read-only",
		"BuildReviewerPrompt includes steering doc path":       "AGENTS.md",
		"BuildReviewerPrompt includes steering doc content":    "Fail closed on malformed verdicts.",
		"BuildReviewerPrompt includes verdict JSON schema":     `"verdict":"approve|revise"`,
		"BuildReviewerPrompt includes access JSON schema":      `"access":"sufficient|insufficient"`,
		"BuildReviewerPrompt says when access is insufficient": "could not read all of the diff or a caller",
		"BuildReviewerPrompt includes claim and blocking keys": `"claim":"...","blocking":true`,
		"BuildReviewerPrompt includes not_checked JSON key":    `"not_checked"`,
	}

	for name, sub := range wantContains {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(got, sub) {
				t.Errorf("BuildReviewerPrompt() missing %q\nprompt:\n%s", sub, got)
			}
		})
	}
}
