package reviewscore_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/reviewscore"
)

const fixtureRoot = "../../testdata/reviewfixtures"

func TestShippedFixtures(t *testing.T) {
	fsys := os.DirFS(fixtureRoot)
	fixtures, err := reviewscore.LoadFixtures(fsys)
	if err != nil {
		t.Fatal(err)
	}

	wantIDs := []string{
		"contract-regression", "control-retry", "control-wiring", "omitted-criterion",
		"rejected-design", "retry-off-by-one", "unused-option", "wrong-caller-wiring",
	}
	var gotIDs []string
	for _, fx := range fixtures {
		gotIDs = append(gotIDs, fx.ID)
	}
	if diff := cmp.Diff(wantIDs, gotIDs); diff != "" {
		t.Fatalf("shipped fixture IDs mismatch (-want +got):\n%s", diff)
	}

	for _, fx := range fixtures {
		for _, tree := range []string{"base", "head"} {
			t.Run("go build when the "+tree+" tree of "+fx.ID+" compiles", func(t *testing.T) {
				cmd := exec.CommandContext(t.Context(), "go", "build", "-o", os.DevNull, "./...")
				cmd.Dir = filepath.Join(fixtureRoot, fx.ID, tree)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("go build failed: %v\n%s", err, out)
				}
			})
		}

		t.Run("Score when a reviewer cites the first acceptable location of each defect in "+fx.ID+" detects all of them", func(t *testing.T) {
			var kept []orchestrator.Finding
			for _, ex := range fx.Expected {
				loc := ex.Locations[0]
				kept = append(kept, orchestrator.Finding{Path: loc.Path, Line: loc.Start, Quote: "q", Claim: "c", Blocking: true})
			}
			verdict := orchestrator.VerdictApprove
			if len(kept) > 0 {
				verdict = orchestrator.VerdictRevise
			}
			res := reviewscore.Score(fx, reviewscore.Observation{
				Review: orchestrator.RawReview{Verdict: verdict, Access: orchestrator.AccessSufficient, Findings: kept}, Kept: kept,
			})

			if res.Status != reviewscore.StatusScored || len(res.Misses) != 0 || len(res.FalsePositives) != 0 || len(res.Detections) != len(fx.Expected) {
				t.Errorf("ideal reviewer result = %+v, want every expected defect detected and nothing else", res)
			}
		})
	}
}

func TestRevision(t *testing.T) {
	fsys := fstest.MapFS{
		"fx/head/a.go":    {Data: []byte("package a\n")},
		"fx/fixture.json": {Data: []byte("{}")},
	}
	first, err := reviewscore.Revision(fsys, "fx")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("Revision when nothing changes returns the same hash", func(t *testing.T) {
		again, err := reviewscore.Revision(fsys, "fx")
		if err != nil {
			t.Fatal(err)
		}
		if first != again {
			t.Errorf("revision changed between identical reads: %s then %s", first, again)
		}
	})

	t.Run("Revision when a file's content changes returns a different hash", func(t *testing.T) {
		fsys["fx/head/a.go"] = &fstest.MapFile{Data: []byte("package b\n")}
		changed, err := reviewscore.Revision(fsys, "fx")
		if err != nil {
			t.Fatal(err)
		}
		if first == changed {
			t.Error("revision did not change after the file content changed")
		}
	})
}

func goodFS() fstest.MapFS {
	return fstest.MapFS{
		"d/head/a.go":      {Data: []byte("1\n2\n3\n")},
		"d/head/note.md":   {Data: []byte("x\n")},
		"d/fixture.json":   {Data: []byte(`{"id":"d","kind":"defect","goal":"g","steering":["note.md"],"expected":[{"id":"e","description":"x","locations":[{"path":"a.go","start":2,"end":3}]}]}`)},
		"ctl/fixture.json": {Data: []byte(`{"id":"ctl","kind":"control","goal":"g"}`)},
	}
}

func TestLoadFixturesAccepts(t *testing.T) {
	got, err := reviewscore.LoadFixtures(goodFS())
	if err != nil {
		t.Fatal(err)
	}
	want := []reviewscore.Fixture{
		{ID: "ctl", Kind: reviewscore.KindControl, Goal: "g"},
		{ID: "d", Kind: reviewscore.KindDefect, Goal: "g", Steering: []string{"note.md"}, Expected: []reviewscore.Expected{
			{ID: "e", Description: "x", Locations: []reviewscore.Location{{Path: "a.go", Start: 2, End: 3}}},
		}},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("LoadFixtures mismatch (-want +got):\n%s", diff)
	}
}

func TestLoadFixturesRejects(t *testing.T) {
	set := func(name, json string) func(fstest.MapFS) {
		return func(m fstest.MapFS) { m[name+"/fixture.json"] = &fstest.MapFile{Data: []byte(json)} }
	}
	tests := map[string]func(fstest.MapFS){
		"LoadFixtures when the id differs from the directory is rejected":             set("d", `{"id":"other","kind":"control","goal":"g"}`),
		"LoadFixtures when a defect fixture lists no expected findings is rejected":   set("d", `{"id":"d","kind":"defect","goal":"g"}`),
		"LoadFixtures when a control lists an expected finding is rejected":           set("ctl", `{"id":"ctl","kind":"control","goal":"g","expected":[{"id":"e","description":"x","locations":[{"path":"a.go","start":1,"end":1}]}]}`),
		"LoadFixtures when the kind is unknown is rejected":                           set("ctl", `{"id":"ctl","kind":"mystery","goal":"g"}`),
		"LoadFixtures when the goal is blank is rejected":                             set("ctl", `{"id":"ctl","kind":"control","goal":" "}`),
		"LoadFixtures when a location line is past the end of the file is rejected":   set("d", `{"id":"d","kind":"defect","goal":"g","expected":[{"id":"e","description":"x","locations":[{"path":"a.go","start":2,"end":9}]}]}`),
		"LoadFixtures when a location file is missing from the head tree is rejected": set("d", `{"id":"d","kind":"defect","goal":"g","expected":[{"id":"e","description":"x","locations":[{"path":"gone.go","start":1,"end":1}]}]}`),
		"LoadFixtures when a location path escapes the tree is rejected":              set("d", `{"id":"d","kind":"defect","goal":"g","expected":[{"id":"e","description":"x","locations":[{"path":"../x.go","start":1,"end":1}]}]}`),
		"LoadFixtures when two expected findings share an id is rejected":             set("d", `{"id":"d","kind":"defect","goal":"g","expected":[{"id":"e","description":"x","locations":[{"path":"a.go","start":1,"end":1}]},{"id":"e","description":"y","locations":[{"path":"a.go","start":1,"end":1}]}]}`),
		"LoadFixtures when a steering file is missing is rejected":                    set("d", `{"id":"d","kind":"defect","goal":"g","steering":["nope.md"],"expected":[{"id":"e","description":"x","locations":[{"path":"a.go","start":1,"end":1}]}]}`),
		"LoadFixtures when fixture.json is not JSON is rejected":                      set("ctl", `not json`),
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			fsys := goodFS()
			mutate(fsys)
			_, err := reviewscore.LoadFixtures(fsys)
			if !errors.Is(err, reviewscore.ErrInvalidFixture) {
				t.Errorf("LoadFixtures error = %v, want error wrapping ErrInvalidFixture", err)
			}
		})
	}
}
