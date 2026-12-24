package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/ianeff/sluice/internal/sandbox"
)

// goldenCase is one run whose `sluice status` output is pinned.
type goldenCase struct {
	name     string
	golden   string
	id, task string
	resume   bool
	wantCode int
	// reviewer, when set, replaces the demo config's reviewer binary.
	reviewer string
}

const (
	repairTask = "id = \"fix-add\"\ngoal = \"Fix calc.Add so TestAdd passes.\"\nallowed_paths = [\"calc.go\"]\nallow_red_base = true\n"
	flakyTask  = "id = \"flaky-review\"\ngoal = \"Exercise a reviewer halt.\"\nallowed_paths = [\"calc.go\"]\nallow_red_base = true\n"
	strictTask = "id = \"fix-add\"\ngoal = \"Fix calc.Add so TestAdd passes.\"\nallowed_paths = [\"calc.go\"]\n"
)

var goldenCases = []goldenCase{
	{name: "status after a run repaired on attempt 2 shows both attempts and the commits each result covers", golden: "repaired.golden", id: "fix-add", task: repairTask},
	{name: "status after the reviewer's reply could not be read shows the halt and what ran before it", golden: "halted.golden", id: "flaky-review", task: flakyTask, wantCode: 2},
	{name: "status after resuming past a halt shows the halt and both rounds of evidence", golden: "resumed.golden", id: "flaky-review", task: flakyTask, resume: true, wantCode: 2},
	{name: "status when the base already fails and the task did not allow it shows the baseline and no attempt", golden: "red-base.golden", id: "fix-add", task: strictTask, wantCode: 2},
	{name: "status after the reviewer's executable is missing shows the prerequisite halt, the writer's prerequisite line and nothing provisioned", golden: "reviewer-prerequisite.golden", id: "fix-add", task: repairTask, wantCode: 2, reviewer: "sluice-no-such-reviewer"},
}

// TestStatusGolden pins what `sluice status <id>` prints for runs that
// succeed, halt, resume, stop on a red base and fail a prerequisite, read back from the store by a
// fresh process. The golden files in testdata/status are written by hand and
// reviewed by hand: when the output is meant to change, edit them.
func TestStatusGolden(t *testing.T) {
	t.Parallel()

	if !sandbox.Detect().Available() {
		t.Skip("the demo verify floor runs confined only where a kernel sandbox exists; its output differs without one")
	}
	binPath, fakeAgent := buildSluiceBinaryForTest(t)

	for _, tc := range goldenCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := statusAfter(t, binPath, fakeAgent, tc)
			want, err := os.ReadFile(filepath.Join("testdata", "status", tc.golden))
			if err != nil {
				t.Fatalf("no golden file: %v\n--- got ---\n%s", err, got)
			}
			if got != string(want) {
				t.Errorf("status differs from %s\n--- want ---\n%s\n--- got ---\n%s", tc.golden, want, got)
			}
		})
	}
}

// statusAfter runs tc's task (and resume, if asked) in a fresh demo repository
// and returns the normalized `sluice status` output.
func statusAfter(t *testing.T, binPath, fakeAgent string, tc goldenCase) string {
	t.Helper()
	repoDir, tasksDir := initDemoCalcRepo(t, fakeAgent)
	if tc.reviewer != "" {
		cfgPath, pinned := filepath.Join(repoDir, "sluice.toml"), fmt.Sprintf("binary = %q", fakeAgent)
		cfg := readText(t, cfgPath)
		i := strings.LastIndex(cfg, pinned) // the [reviewer] table comes last
		writeText(t, cfgPath, cfg[:i]+fmt.Sprintf("binary = %q", tc.reviewer)+cfg[i+len(pinned):])
	}
	taskPath := filepath.Join(tasksDir, tc.id+".toml")
	writeText(t, taskPath, tc.task)

	code, out, errOut := execSluice(t, binPath, "run", "-repo", repoDir, "-task", taskPath)
	if code != tc.wantCode {
		t.Fatalf("run exit = %d, want %d\n%s\n%s", code, tc.wantCode, out, errOut)
	}
	if tc.resume {
		if code, out, errOut := execSluice(t, binPath, "resume", tc.id, "-repo", repoDir); code != 0 {
			t.Fatalf("resume exit = %d, want 0\n%s\n%s", code, out, errOut)
		}
	}
	code, out, errOut = execSluice(t, binPath, "status", tc.id, "-repo", repoDir)
	if code != 0 {
		t.Fatalf("status exit = %d\n%s", code, errOut)
	}
	return strings.ReplaceAll(normalizeStatus(out, repoDir), fakeAgent, "<fake-agent>")
}

var (
	shaPattern      = regexp.MustCompile(`\b[0-9a-f]{7}\b`)
	durationPattern = regexp.MustCompile(`\b\d+(\.\d+)?(ms|µs|s)\b`)
	backendPattern  = regexp.MustCompile(`confined (sandbox-exec|bwrap)`)
)

// normalizeStatus replaces what differs between runs and hosts: the temporary
// repository path, commit ids, durations and the sandbox backend's name.
func normalizeStatus(out, repoDir string) string {
	out = strings.ReplaceAll(out, repoDir, "<repo>")
	out = backendPattern.ReplaceAllString(out, "confined <backend>")
	out = durationPattern.ReplaceAllString(out, "<dur>")
	return shaPattern.ReplaceAllString(out, "<sha>")
}
