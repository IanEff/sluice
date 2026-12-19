package workspace_test

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/workspace"
)

var _ orchestrator.Workspace = (*workspace.Git)(nil)

func TestMain(m *testing.M) {
	stateDir, err := os.MkdirTemp("", "sluice-workspace-test-state-*")
	if err != nil {
		slog.Error("create test XDG_STATE_HOME", "err", err)
		os.Exit(1)
	}
	if err := os.Setenv("XDG_STATE_HOME", stateDir); err != nil {
		if rmErr := os.RemoveAll(stateDir); rmErr != nil {
			slog.Warn("remove test XDG_STATE_HOME", "path", stateDir, "err", rmErr)
		}
		slog.Error("set test XDG_STATE_HOME", "err", err)
		os.Exit(1)
	}
	code := m.Run()
	if err := os.RemoveAll(stateDir); err != nil {
		slog.Warn("remove test XDG_STATE_HOME", "path", stateDir, "err", err)
	}
	os.Exit(code)
}

const initialAppSrc = "package app\n\nfunc Run() int {\n\treturn 1\n}\n"

func initRepo(t *testing.T) (repoDir string, ws *workspace.Git, baseSHA string) {
	t.Helper()

	rawDir := t.TempDir()
	resolved, err := filepath.EvalSymlinks(rawDir)
	if err != nil {
		t.Fatal(err)
	}
	repoDir = filepath.Join(resolved, "repo")
	if err := os.MkdirAll(repoDir, 0o750); err != nil {
		t.Fatal(err)
	}

	gitRun(t, repoDir, "init", "-b", "main")
	writeFile(t, filepath.Join(repoDir, "internal", "app.go"), initialAppSrc)
	writeFile(t, filepath.Join(repoDir, ".github", "ci.yml"), "name: ci\n")
	writeFile(t, filepath.Join(repoDir, "empty.txt"), "")

	gitRun(t, repoDir, "add", "-A")
	gitRun(t, repoDir, "-c", "user.name=test", "-c", "user.email=test@localhost", "commit", "-m", "initial")

	ws, err = workspace.Open(t.Context(), repoDir)
	if err != nil {
		t.Fatalf("Open() unexpected err: %v", err)
	}
	if ws.RepoRoot() != repoDir {
		t.Fatalf("RepoRoot() = %q, want %q", ws.RepoRoot(), repoDir)
	}

	out, err := exec.Command("git", "-C", repoDir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return repoDir, ws, string(out[:len(out)-1])
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestGitLifecycle_Success(t *testing.T) {
	t.Parallel()

	mask := orchestrator.WriterMask([]string{"internal/**"}, []string{".git/**", ".github/**"})

	t.Run("FinalizeTurn when writer edits and adds allowed files commits checkpoint without touching main checkout", func(t *testing.T) {
		t.Parallel()

		repoDir, ws, baseSHA := initRepo(t)
		wtDir, branch, gotBase, err := ws.Provision(t.Context(), "add-feat", "main")
		if err != nil {
			t.Fatalf("Provision() unexpected err: %v", err)
		}
		if branch != "sluice/add-feat" || gotBase != baseSHA {
			t.Fatalf("Provision() = (%q, %q), want (sluice/add-feat, %q)", branch, gotBase, baseSHA)
		}

		// Unstaged edit exercises leading-space `" M internal/app.go\x00"` in status -z.
		writeFile(t, filepath.Join(wtDir, "internal", "app.go"), "package app\n\nfunc Run() int {\n\treturn 2\n}\n")
		writeFile(t, filepath.Join(wtDir, "internal", "extra.go"), "package app\n")

		newSHA, changed, violations, err := ws.FinalizeTurn(t.Context(), wtDir, mask, "sluice(add-feat): attempt 1")
		if err != nil {
			t.Fatalf("FinalizeTurn() unexpected err: %v", err)
		}
		if newSHA == baseSHA {
			t.Errorf("FinalizeTurn() did not advance HEAD from %q", baseSHA)
		}
		if len(violations) != 0 {
			t.Errorf("FinalizeTurn() violations = %v, want empty", violations)
		}
		if diff := cmp.Diff([]string{"internal/app.go", "internal/extra.go"}, changed); diff != "" {
			t.Errorf("changed files mismatch (-want +got):\n%s", diff)
		}

		// Negative-space check: main checkout must still hold the original file.
		mainBytes, err := os.ReadFile(filepath.Join(repoDir, "internal", "app.go"))
		if err != nil {
			t.Fatal(err)
		}
		if string(mainBytes) != initialAppSrc {
			t.Errorf("main checkout was mutated:\n%s", mainBytes)
		}

		// OpenDirFS reads committed file from worktree; ResetTo rewinds back to baseSHA.
		fsys, err := ws.OpenDirFS(wtDir)
		if err != nil {
			t.Fatalf("OpenDirFS() unexpected err: %v", err)
		}
		if _, err := fs.ReadFile(fsys, "internal/extra.go"); err != nil {
			t.Errorf("OpenDirFS ReadFile(internal/extra.go) err: %v", err)
		}

		writeFile(t, filepath.Join(wtDir, "untracked.tmp"), "dirty")
		if err := ws.ResetTo(t.Context(), wtDir, baseSHA); err != nil {
			t.Fatalf("ResetTo() unexpected err: %v", err)
		}
		if _, err := os.Stat(filepath.Join(wtDir, "internal", "extra.go")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("ResetTo() left committed file from later SHA: err = %v", err)
		}
		if _, err := os.Stat(filepath.Join(wtDir, "untracked.tmp")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("ResetTo() left untracked file behind: err = %v", err)
		}
	})

	t.Run("FinalizeTurn when agent leaves gitignored files deletes them so they cannot reach verify", func(t *testing.T) {
		t.Parallel()

		repoDir, ws, _ := initRepo(t)
		writeFile(t, filepath.Join(repoDir, ".git", "info", "exclude"), "go.work\n*.local\n")
		wtDir, _, _, err := ws.Provision(t.Context(), "ignored", "main")
		if err != nil {
			t.Fatalf("Provision() unexpected err: %v", err)
		}

		writeFile(t, filepath.Join(wtDir, "internal", "app.go"), "package app\n// allowed\n")
		writeFile(t, filepath.Join(wtDir, "go.work"), "go 1.26\nuse ../../../../evil\n")
		writeFile(t, filepath.Join(wtDir, "internal", "cache.local"), "x")

		_, changed, violations, err := ws.FinalizeTurn(t.Context(), wtDir, mask, "sluice(ignored): attempt 1")
		if err != nil {
			t.Fatalf("FinalizeTurn() unexpected err: %v", err)
		}
		if len(violations) != 0 {
			t.Errorf("violations = %q, want none", violations)
		}
		if diff := cmp.Diff([]string{"internal/app.go"}, changed); diff != "" {
			t.Errorf("changed mismatch (-want +got):\n%s", diff)
		}
		for _, rel := range []string{"go.work", "internal/cache.local"} {
			if _, err := os.Stat(filepath.Join(wtDir, rel)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("gitignored %s survived FinalizeTurn: err = %v", rel, err)
			}
		}
	})

	t.Run("FinalizeTurn when agent touches protected or disallowed path wipes worktree back to HEAD", func(t *testing.T) {
		t.Parallel()

		_, ws, baseSHA := initRepo(t)
		wtDir, _, _, err := ws.Provision(t.Context(), "bad-mask", "main")
		if err != nil {
			t.Fatalf("Provision() unexpected err: %v", err)
		}

		writeFile(t, filepath.Join(wtDir, "internal", "app.go"), "package app\n// allowed\n")
		writeFile(t, filepath.Join(wtDir, ".github", "ci.yml"), "name: pwned\n")
		writeFile(t, filepath.Join(wtDir, "README.md"), "outside internal/**\n")

		gotSHA, changed, violations, err := ws.FinalizeTurn(t.Context(), wtDir, mask, "should-not-commit")
		if err != nil {
			t.Fatalf("FinalizeTurn() unexpected err: %v", err)
		}
		if gotSHA != baseSHA {
			t.Errorf("HEAD = %q, want unchanged %q", gotSHA, baseSHA)
		}
		if diff := cmp.Diff([]string{"internal/app.go"}, changed); diff != "" {
			t.Errorf("changed mismatch (-want +got):\n%s", diff)
		}
		if diff := cmp.Diff([]string{".github/ci.yml", "README.md"}, violations); diff != "" {
			t.Errorf("violations mismatch (-want +got):\n%s", diff)
		}

		// Both protected tracked edits and untracked disallowed files must be wiped.
		ciBytes, err := os.ReadFile(filepath.Join(wtDir, ".github", "ci.yml"))
		if err != nil {
			t.Fatal(err)
		}
		if string(ciBytes) != "name: ci\n" {
			t.Errorf(".github/ci.yml was not reverted: got %q", ciBytes)
		}
		if _, err := os.Stat(filepath.Join(wtDir, "README.md")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("untracked README.md survived wipe: err = %v", err)
		}
	})

	t.Run("Remove deletes worktree directory and deletes git branch only when deleteBranch is true", func(t *testing.T) {
		t.Parallel()

		repoDir, ws, _ := initRepo(t)

		wtLand, brLand, _, err := ws.Provision(t.Context(), "to-land", "main")
		if err != nil {
			t.Fatal(err)
		}
		if err := ws.Remove(t.Context(), wtLand, false, brLand); err != nil {
			t.Fatalf("Remove(deleteBranch=false) unexpected err: %v", err)
		}
		if _, err := os.Stat(wtLand); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("worktree dir %q still exists after Remove", wtLand)
		}
		if err := exec.Command("git", "-C", repoDir, "rev-parse", "--verify", brLand).Run(); err != nil {
			t.Errorf("branch %q was deleted on land; want preserved: %v", brLand, err)
		}

		wtDrop, brDrop, _, err := ws.Provision(t.Context(), "to-drop", "main")
		if err != nil {
			t.Fatal(err)
		}
		if err := ws.Remove(t.Context(), wtDrop, true, brDrop); err != nil {
			t.Fatalf("Remove(deleteBranch=true) unexpected err: %v", err)
		}
		if err := exec.Command("git", "-C", repoDir, "rev-parse", "--verify", brDrop).Run(); err == nil {
			t.Errorf("branch %q survived drop; want deleted", brDrop)
		}
	})
}

func TestGitVerifyFindings(t *testing.T) {
	t.Parallel()

	_, ws, _ := initRepo(t)
	wtDir, _, _, err := ws.Provision(t.Context(), "citations", "main")
	if err != nil {
		t.Fatal(err)
	}

	// Place a real file directly at ../outside.txt relative to wtDir so a naive
	// filepath.Join implementation would read it, proving os.OpenRoot blocks escape.
	writeFile(t, filepath.Join(filepath.Dir(wtDir), "outside.txt"), "secret-line\n")

	keptSingle := orchestrator.Finding{
		Path:     "internal/app.go",
		Line:     4,
		Quote:    "return 1",
		Claim:    "hardcoded return",
		Blocking: true,
	}
	keptMulti := orchestrator.Finding{
		Path:     "./internal/app.go",
		Line:     3,
		Quote:    "func Run() int {\n\treturn 1",
		Claim:    "missing context parameter",
		Blocking: false,
	}
	dropMissing := orchestrator.Finding{
		Path:     "internal/ghost.go",
		Line:     1,
		Quote:    "package app",
		Claim:    "missing file",
		Blocking: true,
	}
	dropEscape := orchestrator.Finding{
		Path:     "../outside.txt",
		Line:     1,
		Quote:    "secret-line",
		Claim:    "traversal attempt",
		Blocking: true,
	}
	dropEmptyFile := orchestrator.Finding{
		Path:     "empty.txt",
		Line:     1,
		Quote:    "anything",
		Claim:    "0-byte file has zero lines",
		Blocking: false,
	}
	dropOOB := orchestrator.Finding{
		Path:     "internal/app.go",
		Line:     99,
		Quote:    "return 1",
		Claim:    "hallucinated line number",
		Blocking: true,
	}
	dropMismatch := orchestrator.Finding{
		Path:     "internal/app.go",
		Line:     4,
		Quote:    "return 999",
		Claim:    "hallucinated quote",
		Blocking: true,
	}

	input := []orchestrator.Finding{
		keptSingle,
		keptMulti,
		dropMissing,
		dropEscape,
		dropEmptyFile,
		dropOOB,
		dropMismatch,
	}

	kept, dropped, err := ws.VerifyFindings(t.Context(), wtDir, input)
	if err != nil {
		t.Fatalf("VerifyFindings() unexpected err: %v", err)
	}

	wantKept := []orchestrator.Finding{keptSingle, keptMulti}
	if diff := cmp.Diff(wantKept, kept); diff != "" {
		t.Errorf("kept findings mismatch (-want +got):\n%s", diff)
	}

	wantDropped := []orchestrator.DroppedFinding{
		{Finding: dropMissing, Reason: orchestrator.DropMissingFile},
		{Finding: dropEscape, Reason: orchestrator.DropMissingFile},
		{Finding: dropEmptyFile, Reason: orchestrator.DropLineOOB},
		{Finding: dropOOB, Reason: orchestrator.DropLineOOB},
		{Finding: dropMismatch, Reason: orchestrator.DropQuoteMismatch},
	}
	if diff := cmp.Diff(wantDropped, dropped); diff != "" {
		t.Errorf("dropped findings mismatch (-want +got):\n%s", diff)
	}
}

func TestGitWorktreeStateDir_Success(t *testing.T) {
	t.Run("Provision when XDG_STATE_HOME is a symlink resolves it places worktree outside .git and isolates same-basename clones", func(t *testing.T) {

		rawRoot := t.TempDir()
		resolvedRoot, err := filepath.EvalSymlinks(rawRoot)
		if err != nil {
			t.Fatal(err)
		}
		realState := filepath.Join(resolvedRoot, "real-state")
		if err := os.MkdirAll(realState, 0o700); err != nil {
			t.Fatal(err)
		}
		symlinkState := filepath.Join(resolvedRoot, "linked-state")
		if err := os.Symlink(realState, symlinkState); err != nil {
			t.Fatal(err)
		}

		repoA := initRepoAt(t, filepath.Join(resolvedRoot, "clone-a", "repo"))
		repoB := initRepoAt(t, filepath.Join(resolvedRoot, "clone-b", "repo"))

		t.Setenv("XDG_STATE_HOME", symlinkState)

		wtA, _, _, err := repoA.Provision(t.Context(), "fix-add", "main")
		if err != nil {
			t.Fatalf("repoA.Provision() unexpected err: %v", err)
		}
		wtB, _, _, err := repoB.Provision(t.Context(), "fix-add", "main")
		if err != nil {
			t.Fatalf("repoB.Provision() unexpected err: %v", err)
		}

		wantPrefix := filepath.Join(realState, "sluice", "worktrees") + string(filepath.Separator)
		if !strings.HasPrefix(wtA, wantPrefix) {
			t.Errorf("wtA = %q, want canonical prefix %q", wtA, wantPrefix)
		}
		if !strings.HasPrefix(wtB, wantPrefix) {
			t.Errorf("wtB = %q, want canonical prefix %q", wtB, wantPrefix)
		}
		if wtA == wtB {
			t.Errorf("same-basename clones collided at %q", wtA)
		}
		for seg := range strings.SplitSeq(filepath.ToSlash(wtA), "/") {
			if strings.EqualFold(seg, ".git") {
				t.Errorf("worktree path %q contains a .git segment", wtA)
			}
		}
	})

	t.Run("Provision via Open uses XDG_STATE_HOME when absolute and falls back to HOME/.local/state when empty or relative", func(t *testing.T) {
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		_, ws, _ := initRepo(t)
		xdgAbs := filepath.Join(root, "custom-xdg-state")
		fakeHome := filepath.Join(root, "fake-home")

		cases := map[string]struct {
			xdg        string
			wantPrefix string
		}{
			"Provision when XDG_STATE_HOME is absolute provisions under XDG_STATE_HOME/sluice/worktrees": {
				xdg:        xdgAbs,
				wantPrefix: filepath.Join(xdgAbs, "sluice", "worktrees") + string(filepath.Separator),
			},
			"Provision when XDG_STATE_HOME is empty falls back to HOME/.local/state/sluice/worktrees": {
				xdg:        "",
				wantPrefix: filepath.Join(fakeHome, ".local", "state", "sluice", "worktrees") + string(filepath.Separator),
			},
			"Provision when XDG_STATE_HOME is relative ignores it and falls back to HOME/.local/state/sluice/worktrees": {
				xdg:        "relative/state",
				wantPrefix: filepath.Join(fakeHome, ".local", "state", "sluice", "worktrees") + string(filepath.Separator),
			},
		}

		i := 0
		for name, tc := range cases {
			i++
			taskID := "xdg-case-" + string(rune('a'+i))
			t.Run(name, func(t *testing.T) {
				t.Setenv("HOME", fakeHome)
				t.Setenv("XDG_STATE_HOME", tc.xdg)

				wtDir, _, _, err := ws.Provision(t.Context(), taskID, "main")
				if err != nil {
					t.Fatalf("Provision() unexpected err: %v", err)
				}
				if !strings.HasPrefix(wtDir, tc.wantPrefix) {
					t.Errorf("Provision() worktreeDir = %q, want prefix %q", wtDir, tc.wantPrefix)
				}
			})
		}
	})
}

func initRepoAt(t *testing.T, repoDir string) *workspace.Git {
	t.Helper()
	if err := os.MkdirAll(repoDir, 0o750); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repoDir, "init", "-b", "main")
	writeFile(t, filepath.Join(repoDir, "app.go"), initialAppSrc)
	gitRun(t, repoDir, "add", "-A")
	gitRun(t, repoDir, "-c", "user.name=test", "-c", "user.email=test@localhost", "commit", "-m", "initial")
	ws, err := workspace.Open(t.Context(), repoDir)
	if err != nil {
		t.Fatalf("Open(%s) unexpected err: %v", repoDir, err)
	}
	return ws
}

func TestGitProvision_Error(t *testing.T) {
	t.Parallel()

	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()

	cases := map[string]struct {
		useCanceled bool
		id          string
		baseBranch  string
		wantErr     error
	}{
		"Provision when context is canceled returns context.Canceled": {
			useCanceled: true,
			id:          "valid",
			baseBranch:  "main",
			wantErr:     context.Canceled,
		},
		"Provision when id contains traversal returns ErrInvalidTask": {
			id:         "../escape",
			baseBranch: "main",
			wantErr:    orchestrator.ErrInvalidTask,
		},
		"Provision when baseBranch starts with dash returns ErrInvalidConfig": {
			id:         "valid",
			baseBranch: "--help",
			wantErr:    orchestrator.ErrInvalidConfig,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, ws, _ := initRepo(t)
			ctx := t.Context()
			if tc.useCanceled {
				ctx = canceledCtx
			}
			_, _, _, err := ws.Provision(ctx, tc.id, tc.baseBranch)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("Provision(%q, %q) err = %v, want %v", tc.id, tc.baseBranch, err, tc.wantErr)
			}
		})
	}
}

func TestGitProvisionStateRoot_Error(t *testing.T) {
	cases := map[string]struct {
		xdg, home string
	}{
		"Provision when XDG_STATE_HOME contains a .git component returns ErrInvalidConfig": {
			xdg:  filepath.Join(t.TempDir(), ".git", "state"),
			home: t.TempDir(),
		},
		"Provision when XDG_STATE_HOME is unset and HOME is relative returns ErrInvalidConfig": {
			home: "relative/home",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, ws, _ := initRepo(t)
			t.Setenv("HOME", tc.home)
			t.Setenv("XDG_STATE_HOME", tc.xdg)

			_, _, _, err := ws.Provision(t.Context(), "valid", "main")
			if !errors.Is(err, orchestrator.ErrInvalidConfig) {
				t.Errorf("Provision() err = %v, want ErrInvalidConfig", err)
			}
		})
	}
}
