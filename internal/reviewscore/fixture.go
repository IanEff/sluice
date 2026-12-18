// Package reviewscore scores a reviewer's verdict against hand-written
// expected findings in fixture repositories, and keeps defects detected,
// defects missed, false positives, dropped citations, invalid responses and
// declared gaps apart. It never runs a reviewer: callers supply what the
// reviewer produced.
package reviewscore

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// ErrInvalidFixture is wrapped by every [LoadFixtures] failure caused by the
// fixture's content rather than the filesystem.
var ErrInvalidFixture = errors.New("invalid review fixture")

// Kind says whether a fixture contains known defects or is a clean control.
type Kind string

const (
	// KindDefect marks a fixture whose head tree has at least one expected finding.
	KindDefect Kind = "defect"
	// KindControl marks a fixture with no defect; any finding on it is a false positive.
	KindControl Kind = "control"
)

// Location is an acceptable place to cite an expected finding: a
// repo-relative slash path and an inclusive 1-based line range in the
// fixture's head tree.
type Location struct {
	Path  string `json:"path"`
	Start int    `json:"start"`
	End   int    `json:"end"`
}

// Expected is one known defect, written before any reviewer is scored.
type Expected struct {
	// ID names the defect within its fixture.
	ID string `json:"id"`
	// Description says what is wrong, for the human reading a report.
	Description string `json:"description"`
	// Locations lists the places a finding may cite to count as detecting
	// the defect; any one is enough. Wording is never compared.
	Locations []Location `json:"locations"`
}

// Fixture describes one reviewable change: a base tree and a head tree under
// <ID>/base and <ID>/head, both compiling Go modules, plus the review task.
type Fixture struct {
	// ID is the fixture's directory name.
	ID string `json:"id"`
	// Kind is [KindDefect] or [KindControl].
	Kind Kind `json:"kind"`
	// Goal is the task text the reviewer is given.
	Goal string `json:"goal"`
	// Steering lists head-tree files, such as a rejected-designs note, to
	// pass to the reviewer as steering documents.
	Steering []string `json:"steering,omitempty"`
	// Expected is the defect list. It is empty exactly when Kind is [KindControl].
	Expected []Expected `json:"expected,omitempty"`
}

// LoadFixtures reads every <id>/fixture.json under fsys, in ID order. It
// rejects a fixture whose ID differs from its directory, whose kind and
// expected list disagree, or whose locations or steering files do not exist
// in the head tree with in-range lines, wrapping [ErrInvalidFixture].
func LoadFixtures(fsys fs.FS) ([]Fixture, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("read fixture root: %w", err)
	}
	var out []Fixture
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		raw, err := fs.ReadFile(fsys, path.Join(e.Name(), "fixture.json"))
		if err != nil {
			return nil, fmt.Errorf("fixture %s: %w", e.Name(), err)
		}
		var fx Fixture
		if err := json.Unmarshal(raw, &fx); err != nil {
			return nil, fmt.Errorf("fixture %s: decode: %w: %w", e.Name(), ErrInvalidFixture, err)
		}
		if err := validateFixture(fsys, e.Name(), fx); err != nil {
			return nil, fmt.Errorf("fixture %s: %w: %w", e.Name(), ErrInvalidFixture, err)
		}
		out = append(out, fx)
	}
	return out, nil
}

// Revision returns a hex SHA-256 over every file path and content under the
// fixture's directory, so a recorded run names the exact fixture it scored.
// The hash is independent of directory-walk order.
func Revision(fsys fs.FS, id string) (string, error) {
	h := sha256.New()
	err := fs.WalkDir(fsys, id, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%s\x00%d\x00", p, len(b))
		h.Write(b)
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("hash fixture %s: %w", id, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func validateFixture(fsys fs.FS, dir string, fx Fixture) error {
	if fx.ID != dir {
		return fmt.Errorf("id %q does not match directory", fx.ID)
	}
	if strings.TrimSpace(fx.Goal) == "" {
		return errors.New("empty goal")
	}
	switch fx.Kind {
	case KindDefect:
		if len(fx.Expected) == 0 {
			return errors.New("defect fixture has no expected findings")
		}
	case KindControl:
		if len(fx.Expected) != 0 {
			return errors.New("control fixture must not list expected findings")
		}
	default:
		return fmt.Errorf("unknown kind %q", fx.Kind)
	}

	for _, s := range fx.Steering {
		if _, err := fs.Stat(fsys, path.Join(dir, "head", s)); err != nil {
			return fmt.Errorf("steering file %s: %w", s, err)
		}
	}

	var seen []string
	for _, ex := range fx.Expected {
		if ex.ID == "" || ex.Description == "" || len(ex.Locations) == 0 {
			return fmt.Errorf("expected finding %q needs an id, description and location", ex.ID)
		}
		if slices.Contains(seen, ex.ID) {
			return fmt.Errorf("duplicate expected id %q", ex.ID)
		}
		seen = append(seen, ex.ID)
		for _, loc := range ex.Locations {
			if err := validateLocation(fsys, dir, loc); err != nil {
				return fmt.Errorf("expected %s: %w", ex.ID, err)
			}
		}
	}
	return nil
}

func validateLocation(fsys fs.FS, dir string, loc Location) error {
	if loc.Path != path.Clean(loc.Path) || path.IsAbs(loc.Path) {
		return fmt.Errorf("location path %q is not a clean relative path", loc.Path)
	}
	b, err := fs.ReadFile(fsys, path.Join(dir, "head", loc.Path))
	if err != nil {
		return fmt.Errorf("location file: %w", err)
	}
	lines := strings.Count(string(b), "\n")
	if loc.Start < 1 || loc.End < loc.Start || loc.End > lines {
		return fmt.Errorf("location %s:%d-%d outside the file's %d lines", loc.Path, loc.Start, loc.End, lines)
	}
	return nil
}
