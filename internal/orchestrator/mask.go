package orchestrator

import (
	"io/fs"
	"path"
	"slices"
	"strings"
)

// FileMask bounds which repo-relative paths an agent turn can mutate. Deny always overrides Allow. An empty Allow makes the turn read-only.
type FileMask struct {
	Allow []string `json:"allow"` // nil/empty => strictly read-only (zero writes allowed)
	Deny  []string `json:"deny"`  // Deny always wins over Allow
}

// WriterMask returns a write boundary, permitting allowed globs while always blocking protected paths and .git metadata.
func WriterMask(allowed, protected []string) FileMask {
	return FileMask{
		Allow: slices.Clone(allowed),
		Deny:  slices.Concat(protected, []string{".git", ".git/**"}),
	}
}

// ReviewerMask returns a read-only boundary.
func ReviewerMask() FileMask {
	return FileMask{Allow: nil}
}

// TestOnlyMask permits writes only to Go test files and testdata directories
// while blocking protected paths and .git metadata.
func TestOnlyMask(protected []string) FileMask {
	return WriterMask([]string{"**/*_test.go", "**/testdata/**"}, protected)
}

// ImplOnlyMask permits writes to allowed paths while blocking all *_test.go
// files, protected paths, and .git metadata.
func ImplOnlyMask(allowed, protected []string) FileMask {
	return WriterMask(allowed, slices.Concat(protected, []string{"**/*_test.go"}))
}

// Allows reports whether relPath may be written under m. Paths that are empty,
// absolute, ".", "..", contain traversal or backslashes, or touch .git metadata
// always return false.
func (m FileMask) Allows(relPath string) bool {
	// read-only
	if len(m.Allow) == 0 {
		return false
	}
	p, valid := cleanRelPath(relPath)
	if !valid {
		return false
	}

	matches := func(pattern string) bool {
		return matchGlob(pattern, p)
	}
	if slices.ContainsFunc(m.Deny, matches) {
		return false
	}
	return slices.ContainsFunc(m.Allow, matches)
}

func cleanRelPath(relPath string) (string, bool) {
	p := strings.TrimSpace(relPath)
	if p == "." || !fs.ValidPath(p) || strings.Contains(p, `\`) {
		return "", false
	}
	if slices.Contains(strings.Split(p, "/"), ".git") {
		return "", false
	}
	return p, true
}

func matchGlob(pattern, relPath string) bool {
	if pattern == "" {
		return false
	}
	return matchSegments(strings.Split(path.Clean(pattern), "/"), strings.Split(relPath, "/"))
}

func matchSegments(pat, segs []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			for len(pat) > 1 && pat[1] == "**" {
				pat = pat[1:]
			}
			if len(pat) == 1 {
				return true
			}
			for i := 0; i <= len(segs); i++ {
				if matchSegments(pat[1:], segs[i:]) {
					return true
				}
			}
			return false
		}
		if len(segs) == 0 {
			return false
		}
		ok, err := path.Match(pat[0], segs[0])
		if err != nil || !ok {
			return false
		}
		pat = pat[1:]
		segs = segs[1:]
	}
	return len(segs) == 0
}
