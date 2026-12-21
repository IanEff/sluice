//go:build integration

package reviewscore_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ianeff/sluice/internal/agent"
	"github.com/ianeff/sluice/internal/executor"
	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/reviewscore"
	"github.com/ianeff/sluice/internal/sandbox"
	"github.com/ianeff/sluice/internal/workspace"
)

// TestLiveReviewQuality runs each pinned live reviewer over every shipped
// fixture and scores the verdicts. It spends API tokens, so it runs only
// with -tags integration and only for vendors whose model is pinned in
// SLUICE_REVIEWSCORE_<VENDOR>_MODEL (for example
// SLUICE_REVIEWSCORE_CODEX_MODEL=gpt-6-luna). Optional settings:
// SLUICE_REVIEWSCORE_<VENDOR>_BINARY overrides the CLI on PATH,
// SLUICE_REVIEWSCORE_SAMPLES sets runs per fixture (default 1), and
// SLUICE_REVIEWSCORE_OUT names a directory that receives one
// [reviewscore.RunRecord] JSON file per run (default: the test's temp dir,
// which is logged).
//
// The test fails only on harness faults, not on a poor score: a score
// describes the reviewer configuration, and an unavailable review is
// recorded as inconclusive.
func TestLiveReviewQuality(t *testing.T) {
	sb := sandbox.Detect()
	if !sb.Available() {
		t.Skip("host kernel sandbox unavailable")
	}
	host, err := executor.New(sb)
	if err != nil {
		t.Fatal(err)
	}
	fsys := os.DirFS(fixtureRoot)
	fixtures, err := reviewscore.LoadFixtures(fsys)
	if err != nil {
		t.Fatal(err)
	}
	samples := 1
	if v := os.Getenv("SLUICE_REVIEWSCORE_SAMPLES"); v != "" {
		if samples, err = strconv.Atoi(v); err != nil || samples < 1 {
			t.Fatalf("SLUICE_REVIEWSCORE_SAMPLES=%q: want a positive integer", v)
		}
	}
	outDir := os.Getenv("SLUICE_REVIEWSCORE_OUT")
	if outDir == "" {
		outDir = t.TempDir()
	}
	t.Logf("run records go to %s", outDir)

	for _, vendor := range []string{"claude", "codex", "agy"} {
		upper := strings.ToUpper(vendor)
		model := os.Getenv("SLUICE_REVIEWSCORE_" + upper + "_MODEL")
		if model == "" {
			t.Logf("skipping %s: SLUICE_REVIEWSCORE_%s_MODEL not set", vendor, upper)
			continue
		}
		pin := orchestrator.AgentPin{Vendor: vendor, Model: model, Binary: os.Getenv("SLUICE_REVIEWSCORE_" + upper + "_BINARY")}
		if err := pin.Validate("reviewer"); err != nil {
			t.Fatal(err)
		}
		cli := pin.Binary
		if cli == "" {
			if cli, err = exec.LookPath(vendor); err != nil {
				t.Logf("skipping %s: not on PATH", vendor)
				continue
			}
		}
		version := cliVersion(t, cli)

		var results []reviewscore.Result
		for _, fx := range fixtures {
			revision, err := reviewscore.Revision(fsys, fx.ID)
			if err != nil {
				t.Fatal(err)
			}
			for sample := 1; sample <= samples; sample++ {
				t.Run("Review when "+vendor+" reviews "+fx.ID+" sample "+strconv.Itoa(sample)+" records a scored run", func(t *testing.T) {
					wt := t.TempDir()
					baseSHA, headSHA := buildReviewRepo(t, fixtureRoot, fx.ID, wt)
					docs, _, err := orchestrator.LoadSteeringDocs(os.DirFS(filepath.Join(fixtureRoot, fx.ID, "head")), fx.Steering)
					if err != nil {
						t.Fatal(err)
					}
					prompt := orchestrator.BuildReviewerPrompt(orchestrator.Task{ID: fx.ID, Goal: fx.Goal}, baseSHA, headSHA, docs, nil)

					out, runErr := (&agent.LiveCLI{Exec: host}).Invoke(t.Context(), orchestrator.TurnSpec{
						Role: orchestrator.RoleReviewer, Pin: pin, WorktreeDir: wt, Attempt: 1,
						Prompt: prompt, Mask: orchestrator.ReviewerMask(), Timeout: 10 * time.Minute,
						RequireKernelSandbox: true,
					})
					git, err := workspace.Open(t.Context(), wt)
					if err != nil {
						t.Fatal(err)
					}
					obs, err := reviewscore.Observe(t.Context(), git, wt, out, runErr)
					if err != nil {
						t.Fatal(err)
					}
					res := reviewscore.Score(fx, obs, reviewscore.DefaultPolicy())
					results = append(results, res)

					rec := reviewscore.RunRecord{
						FixtureRevision: revision, Prompt: prompt, Reviewer: pin, CLIVersion: version,
						Sample: sample, Stdout: out.Stdout, Result: res,
					}
					if err := rec.Validate(); err != nil {
						t.Fatal(err)
					}
					b, err := json.MarshalIndent(rec, "", "  ")
					if err != nil {
						t.Fatal(err)
					}
					name := strings.Join([]string{vendor, fx.ID, strconv.Itoa(sample)}, "-") + ".json"
					if err := os.WriteFile(filepath.Join(outDir, name), b, 0o600); err != nil {
						t.Fatal(err)
					}
					t.Logf("%s: status=%s reason=%q detections=%d misses=%v false_positives=%d dropped=%d",
						fx.ID, res.Status, res.Reason, len(res.Detections), res.Misses, len(res.FalsePositives), len(res.Dropped))
				})
			}
		}
		t.Logf("%s %s (%s) tally: %+v", vendor, model, version, reviewscore.Summarize(results))
	}
}

func cliVersion(t *testing.T, cli string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), cli, "--version").CombinedOutput()
	if err != nil {
		t.Fatalf("%s --version: %v\n%s", cli, err, out)
	}
	return strings.TrimSpace(string(out))
}

// buildReviewRepo initialises a git repo in dst with the fixture's base tree
// committed, then its head tree committed on top, and returns both SHAs.
func buildReviewRepo(t *testing.T, root, id, dst string) (baseSHA, headSHA string) {
	t.Helper()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
		cmd.Dir = dst
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	for _, tree := range []string{"base", "head"} {
		clearTree(t, dst)
		copyTree(t, filepath.Join(root, id, tree), dst)
		git("add", "-A")
		git("commit", "-q", "-m", tree)
	}
	return git("rev-parse", "HEAD~1"), git("rev-parse", "HEAD")
}

func clearTree(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() == ".git" {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			t.Fatal(err)
		}
	}
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}
