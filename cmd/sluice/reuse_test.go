package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIReusedRunID_Success(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		finish string // the command that ends the first run
		status string
	}{
		"run when the ID belonged to a dropped run keeps that run's record and transcripts apart": {finish: "drop", status: "dropped"},
		"run when the ID belonged to a landed run keeps that run's record and transcripts apart":  {finish: "land", status: "landed"},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			repoDir, task := initReuseRepo(t, 2)
			runCLI(t, 0, "run", "-task", task("fix-answer", "first goal"), "-repo", repoDir)
			runCLI(t, 0, tc.finish, "fix-answer", "-repo", repoDir)
			if tc.finish == "land" {
				runGitCmd(t, repoDir, "branch", "-D", "sluice/fix-answer")
			}
			runCLI(t, 0, "run", "-task", task("fix-answer", "second goal"), "-repo", repoDir)

			runDir := filepath.Join(repoDir, ".git", "sluice", "runs", "fix-answer")
			archives, err := filepath.Glob(filepath.Join(runDir, "previous", "*"))
			if err != nil {
				t.Fatal(err)
			}
			if len(archives) != 1 {
				t.Fatalf("archived runs = %v, want exactly one under %s/previous", archives, runDir)
			}
			record := readText(t, filepath.Join(archives[0], "run.json"))
			if !strings.Contains(record, "first goal") || !strings.Contains(record, `"status": "`+tc.status+`"`) {
				t.Errorf("archived record is not the %s first run:\n%s", tc.status, record)
			}
			// Only the first run needed a second attempt.
			if got := readText(t, filepath.Join(archives[0], "transcripts", "attempt-02-writer.prompt")); !strings.Contains(got, "first goal") {
				t.Errorf("archived attempt 2 prompt lacks the first goal:\n%s", got)
			}
			if got := readText(t, filepath.Join(runDir, "transcripts", "attempt-01-writer.prompt")); !strings.Contains(got, "second goal") {
				t.Errorf("current attempt 1 prompt lacks the second goal:\n%s", got)
			}
			stale, err := filepath.Glob(filepath.Join(runDir, "transcripts", "attempt-02-*"))
			if err != nil {
				t.Fatal(err)
			}
			if len(stale) != 0 {
				t.Errorf("the first run's transcripts are mixed into the second's: %v", stale)
			}
		})
	}
}

func TestCLIReusedRunID_Error(t *testing.T) {
	t.Parallel()

	t.Run("run when the review queue is full refuses and leaves the dropped run in place", func(t *testing.T) {
		t.Parallel()

		repoDir, task := initReuseRepo(t, 1)
		runCLI(t, 0, "run", "-task", task("fix-answer", "first goal"), "-repo", repoDir)
		runCLI(t, 0, "drop", "fix-answer", "-repo", repoDir)
		runCLI(t, 0, "run", "-task", task("other", "fills the queue"), "-repo", repoDir)
		runCLI(t, 2, "run", "-task", task("fix-answer", "second goal"), "-repo", repoDir)

		runDir := filepath.Join(repoDir, ".git", "sluice", "runs", "fix-answer")
		if got := readText(t, filepath.Join(runDir, "run.json")); !strings.Contains(got, "first goal") {
			t.Errorf("a refused run replaced the dropped record:\n%s", got)
		}
		if _, err := os.Stat(filepath.Join(runDir, "transcripts", "attempt-02-writer.prompt")); err != nil {
			t.Errorf("a refused run moved the dropped transcripts: %v", err)
		}
	})
}

// initReuseRepo builds a repository whose fake writer gets answer.txt wrong on
// its first call for each goal containing "first", and right otherwise. The
// returned function writes a task file.
func initReuseRepo(t *testing.T, maxNeedsHuman int) (repoDir string, task func(id, goal string) string) {
	t.Helper()
	repoDir, scratchDir := initCLITestRepo(t)

	agent := filepath.Join(scratchDir, "agent.sh")
	writeExec(t, agent, `#!/bin/sh
set -eu
prompt="$(cat)"
if [ "$SLUICE_ROLE" = "reviewer" ]; then
  printf '{"verdict":"approve","access":"sufficient","findings":[],"not_checked":[]}\n'
elif [ "$SLUICE_ATTEMPT" = "1" ] && printf '%s' "$prompt" | grep -q "first goal"; then
  printf 'wrong\n' > answer.txt
else
  printf 'fixed\n' > answer.txt
fi
`)
	writeText(t, filepath.Join(repoDir, "sluice.toml"), fmt.Sprintf(`
base_branch       = "main"
verify            = [["sh", "-c", "grep -q '^fixed$' answer.txt"]]
allow_unsandboxed = true
allow_same_vendor = true
max_attempts      = 2
max_needs_human   = %d

[writer]
vendor = "fake"
model  = "fake-v1"
binary = %q

[reviewer]
vendor = "fake"
model  = "fake-v1"
binary = %q
`, maxNeedsHuman, agent, agent))

	return repoDir, func(id, goal string) string {
		path := filepath.Join(scratchDir, id+".toml")
		writeText(t, path, fmt.Sprintf("id = %q\ngoal = %q\nallowed_paths = [\"answer.txt\"]\nallow_red_base = true\n", id, goal))
		return path
	}
}

func runCLI(t *testing.T, wantCode int, args ...string) {
	t.Helper()
	var out, errBuf bytes.Buffer
	if code := run(t.Context(), args, &out, &errBuf); code != wantCode {
		t.Fatalf("sluice %v exit = %d, want %d\nstdout:\n%s\nstderr:\n%s", args, code, wantCode, out.String(), errBuf.String())
	}
}

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
