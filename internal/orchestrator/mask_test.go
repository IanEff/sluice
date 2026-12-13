package orchestrator_test

import (
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/orchestrator"
)

func TestFileMaskAllows_AllowedPaths(t *testing.T) {
	cases := map[string]struct {
		mask orchestrator.FileMask
		path string
	}{
		"Allows when path matches exact Allow entry returns true": {
			mask: orchestrator.FileMask{Allow: []string{"cmd/sluice/main.go"}},
			path: "cmd/sluice/main.go",
		},
		"Allows when path matches single-segment wildcard returns true": {
			mask: orchestrator.FileMask{Allow: []string{"internal/*.go"}},
			path: "internal/mask.go",
		},
		"Allows when path matches single-char and class wildcards returns true": {
			mask: orchestrator.FileMask{Allow: []string{"v[0-9]/a?.go"}},
			path: "v1/ab.go",
		},
		"Allows when nested file matches trailing doublestar returns true": {
			mask: orchestrator.FileMask{Allow: []string{"internal/**"}},
			path: "internal/orchestrator/mask.go",
		},
		"Allows when root file matches leading doublestar returns true": {
			mask: orchestrator.FileMask{Allow: []string{"**/*_test.go"}},
			path: "mask_test.go",
		},
		"Allows when nested file matches leading doublestar returns true": {
			mask: orchestrator.FileMask{Allow: []string{"**/*_test.go"}},
			path: "internal/orchestrator/mask_test.go",
		},
		"Allows when path matches middle doublestar with zero segments returns true": {
			mask: orchestrator.FileMask{Allow: []string{"a/**/b.go"}},
			path: "a/b.go",
		},
		"Allows when path matches middle doublestar with multiple segments returns true": {
			mask: orchestrator.FileMask{Allow: []string{"a/**/b.go"}},
			path: "a/x/y/b.go",
		},
		"Allows when path matches standalone doublestar returns true": {
			mask: orchestrator.FileMask{Allow: []string{"**"}},
			path: "internal/orchestrator/mask.go",
		},
		"Allows when path matches consecutive doublestars returns true": {
			mask: orchestrator.FileMask{Allow: []string{"internal/**/**/mask.go"}},
			path: "internal/orchestrator/mask.go",
		},
		"Allows when dotfile is not .git metadata returns true": {
			mask: orchestrator.FileMask{Allow: []string{"**"}},
			path: ".gitignore",
		},
		"Allows when .github file is allowed and not denied returns true": {
			mask: orchestrator.FileMask{Allow: []string{"**"}},
			path: ".github/workflows/ci.yml",
		},
		"Allows when path matches testdata growth-seam pattern returns true": {
			mask: orchestrator.FileMask{Allow: []string{"**/*_test.go", "**/testdata/**"}},
			path: "internal/orchestrator/testdata/fixture.txtar",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if !tc.mask.Allows(tc.path) {
				t.Errorf("FileMask(%+v).Allows(%q) = false, want true", tc.mask, tc.path)
			}
		})
	}
}

func TestFileMaskAllows_DeniedPaths(t *testing.T) {
	cases := map[string]struct {
		mask orchestrator.FileMask
		path string
	}{
		"Allows when Allow is nil returns false": {
			mask: orchestrator.FileMask{},
			path: "cmd/sluice/main.go",
		},
		"Allows when Allow is empty slice returns false": {
			mask: orchestrator.FileMask{Allow: []string{}},
			path: "cmd/sluice/main.go",
		},
		"Allows when path does not match Allow returns false": {
			mask: orchestrator.FileMask{Allow: []string{"internal/**"}},
			path: "cmd/sluice/main.go",
		},
		"Allows when nested path checked against single-segment wildcard returns false": {
			mask: orchestrator.FileMask{Allow: []string{"internal/*.go"}},
			path: "internal/orchestrator/mask.go",
		},
		"Allows when path matches both Allow and Deny returns false": {
			mask: orchestrator.FileMask{
				Allow: []string{"**"},
				Deny:  []string{".github/**"},
			},
			path: ".github/workflows/ci.yml",
		},
		"Allows when test file is excluded by ImplOnly Deny returns false": {
			mask: orchestrator.FileMask{
				Allow: []string{"internal/**"},
				Deny:  []string{"**/*_test.go"},
			},
			path: "internal/orchestrator/mask_test.go",
		},
		"Allows when Allow pattern is malformed fails closed and returns false": {
			mask: orchestrator.FileMask{Allow: []string{"[unclosed"}},
			path: "a.go",
		},
		"Allows when Allow pattern is empty string returns false": {
			mask: orchestrator.FileMask{Allow: []string{""}},
			path: "a.go",
		},
		"Allows when path is .git file or directory returns false": {
			mask: orchestrator.FileMask{Allow: []string{"**"}},
			path: ".git",
		},
		"Allows when path is inside .git directory returns false": {
			mask: orchestrator.FileMask{Allow: []string{"**"}},
			path: ".git/hooks/pre-commit",
		},
		"Allows when path is nested .git metadata returns false": {
			mask: orchestrator.FileMask{Allow: []string{"**"}},
			path: "sub/.git/config",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if tc.mask.Allows(tc.path) {
				t.Errorf("FileMask(%+v).Allows(%q) = true, want false", tc.mask, tc.path)
			}
		})
	}
}

func TestFileMaskAllows_RejectsTraversalAndInvalidPaths(t *testing.T) {
	allowAll := orchestrator.FileMask{Allow: []string{"**"}}

	cases := map[string]string{
		"Allows when path is empty string returns false":               "",
		"Allows when path is whitespace only returns false":            "   ",
		"Allows when path is repo root dot returns false":              ".",
		"Allows when path has leading dot-slash returns false":         "./internal/mask.go",
		"Allows when path has interior dot segment returns false":      "internal/./mask.go",
		"Allows when path escapes root with dotdot returns false":      "../secret.txt",
		"Allows when path has interior dotdot traversal returns false": "internal/../../.git/config",
		"Allows when path is absolute unix path returns false":         "/etc/passwd",
		"Allows when path has trailing slash returns false":            "internal/",
		"Allows when path has double slash returns false":              "internal//mask.go",
		"Allows when path uses backslash traversal returns false":      `..\secret.txt`,
		"Allows when path uses backslash separators returns false":     `internal\orchestrator\mask.go`,
	}

	for name, relPath := range cases {
		t.Run(name, func(t *testing.T) {
			if allowAll.Allows(relPath) {
				t.Errorf("FileMask{Allow: [**]}.Allows(%q) = true, want false", relPath)
			}
		})
	}
}

func TestWriterMask(t *testing.T) {
	allowed := []string{"internal/**"}
	protected := []string{".github/**", "AGENTS.md"}

	mask := orchestrator.WriterMask(allowed, protected)

	// Mutate caller slices to verify WriterMask does not alias caller backing arrays.
	allowed[0] = "cmd/**"
	protected[0] = "README.md"

	t.Run("WriterMask when caller mutates input slices preserves original Allow", func(t *testing.T) {
		want := []string{"internal/**"}
		if diff := cmp.Diff(want, mask.Allow); diff != "" {
			t.Errorf("WriterMask().Allow mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("WriterMask when checking allowed path returns true", func(t *testing.T) {
		if !mask.Allows("internal/orchestrator/mask.go") {
			t.Errorf("WriterMask.Allows(%q) = false, want true", "internal/orchestrator/mask.go")
		}
	})

	denied := map[string]string{
		"WriterMask when checking protected glob returns false":     ".github/workflows/ci.yml",
		"WriterMask when checking protected file returns false":     "AGENTS.md",
		"WriterMask when checking .git metadata returns false":      ".git/config",
		"WriterMask when checking path outside Allow returns false": "cmd/sluice/main.go",
	}

	for name, relPath := range denied {
		t.Run(name, func(t *testing.T) {
			if mask.Allows(relPath) {
				t.Errorf("WriterMask.Allows(%q) = true, want false", relPath)
			}
		})
	}
}

func TestReviewerMask(t *testing.T) {
	got := orchestrator.ReviewerMask()
	want := orchestrator.FileMask{}

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("ReviewerMask() mismatch (-want +got):\n%s", diff)
	}

	cases := map[string]string{
		"ReviewerMask when checking source file returns false": "internal/orchestrator/mask.go",
		"ReviewerMask when checking root file returns false":   "README.md",
		"ReviewerMask when checking .git file returns false":   ".git/config",
	}

	for name, relPath := range cases {
		t.Run(name, func(t *testing.T) {
			if got.Allows(relPath) {
				t.Errorf("ReviewerMask().Allows(%q) = true, want false", relPath)
			}
		})
	}
}

func TestTestOnlyMask(t *testing.T) {
	mask := orchestrator.TestOnlyMask([]string{".github/**"})

	allowed := map[string]string{
		"TestOnlyMask when path is root _test.go returns true":           "mask_test.go",
		"TestOnlyMask when path is nested _test.go returns true":         "internal/orchestrator/mask_test.go",
		"TestOnlyMask when path is nested testdata fixture returns true": "internal/orchestrator/testdata/case.txtar",
	}
	for name, relPath := range allowed {
		t.Run(name, func(t *testing.T) {
			if !mask.Allows(relPath) {
				t.Errorf("TestOnlyMask.Allows(%q) = false, want true", relPath)
			}
		})
	}

	denied := map[string]string{
		"TestOnlyMask when path is production Go source returns false":    "internal/orchestrator/mask.go",
		"TestOnlyMask when path is protected workflow test returns false": ".github/workflows/ci_test.go",
		"TestOnlyMask when path is .git metadata returns false":           ".git/config",
	}
	for name, relPath := range denied {
		t.Run(name, func(t *testing.T) {
			if mask.Allows(relPath) {
				t.Errorf("TestOnlyMask.Allows(%q) = true, want false", relPath)
			}
		})
	}
}

func TestImplOnlyMask(t *testing.T) {
	mask := orchestrator.ImplOnlyMask([]string{"**"}, []string{".github/**"})

	t.Run("ImplOnlyMask when path is production Go source returns true", func(t *testing.T) {
		if !mask.Allows("internal/orchestrator/mask.go") {
			t.Errorf("ImplOnlyMask.Allows(%q) = false, want true", "internal/orchestrator/mask.go")
		}
	})

	denied := map[string]string{
		"ImplOnlyMask when path is root _test.go returns false":      "mask_test.go",
		"ImplOnlyMask when path is nested _test.go returns false":    "internal/orchestrator/mask_test.go",
		"ImplOnlyMask when path is protected workflow returns false": ".github/workflows/ci.yml",
		"ImplOnlyMask when path is .git metadata returns false":      ".git/config",
	}
	for name, relPath := range denied {
		t.Run(name, func(t *testing.T) {
			if mask.Allows(relPath) {
				t.Errorf("ImplOnlyMask.Allows(%q) = true, want false", relPath)
			}
		})
	}
}
