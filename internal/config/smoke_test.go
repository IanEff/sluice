package config_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/config"
	"github.com/ianeff/sluice/internal/orchestrator"
)

// smokeHoldSec is the SMOKE_HOLD_SEC these tests pass to setup.sh; long
// enough that a gate check which held on a red base would show in the timing.
const smokeHoldSec = "30"

// smokeRound is the part of one round's config and task that the smoke
// README promises the operator.
type smokeRound struct {
	Writer, Reviewer orchestrator.AgentPin
	Verify           [][]string
	MaxAttempts      int
	TurnTimeoutSec   int
	ID               string
	AllowedPaths     []string
	AllowRedBase     bool
	// WriterSleeps reports whether the goal tells the writer to run
	// `sleep <SMOKE_HOLD_SEC>` before editing.
	WriterSleeps bool
}

func TestSmokeSetup_RoundConfigsLoad(t *testing.T) {
	t.Parallel()
	root, bins := runSmokeSetup(t)

	codex := orchestrator.AgentPin{Vendor: "codex", Model: "gpt-6-luna", Binary: bins.codex}
	claude := orchestrator.AgentPin{Vendor: "claude", Model: "claude-sonnet-5-5", Binary: bins.claude}
	badCodex := codex
	badCodex.Model = "gpt-0-nope"
	goTest := []string{"go", "test", "./..."}
	calcOnly := []string{"calc.go"}

	tests := map[string]struct {
		config, task string
		want         smokeRound
	}{
		"load live round when built expects codex writing, claude reviewing and the hidden changelog check": {
			config: "live/sluice.toml", task: "live/task.toml",
			want: smokeRound{
				Writer: codex, Reviewer: claude,
				Verify:      [][]string{goTest, {"sh", "-c", "grep -q fix-add CHANGELOG.md || { echo CHANGELOG.md must mention fix-add; exit 1; }"}},
				MaxAttempts: 2, TurnTimeoutSec: 600,
				ID: "fix-add", AllowedPaths: []string{"calc.go", "CHANGELOG.md"}, AllowRedBase: true,
			},
		},
		"load ctrlc round when built expects the writer told to sleep and the gate check to hold SMOKE_HOLD_SEC seconds": {
			config: "ctrlc/sluice.toml", task: "ctrlc/task.toml",
			want: smokeRound{
				Writer: codex, Reviewer: claude,
				Verify:      [][]string{goTest, {"sh", "-c", "go test ./... >/dev/null 2>&1 || exit 0; echo tests pass, holding " + smokeHoldSec + " seconds for the interrupt; sleep " + smokeHoldSec}},
				MaxAttempts: 2, TurnTimeoutSec: 600,
				ID: "fix-add", AllowedPaths: calcOnly, AllowRedBase: true, WriterSleeps: true,
			},
		},
		"load badreview round when built expects a codex reviewer pinned to a model that does not exist": {
			config: "badreview/sluice.toml", task: "badreview/task.toml",
			want: smokeRound{
				Writer: claude, Reviewer: badCodex, Verify: [][]string{goTest},
				MaxAttempts: 2, TurnTimeoutSec: 600,
				ID: "fix-add", AllowedPaths: calcOnly, AllowRedBase: true,
			},
		},
		"load badreview fixed config when built expects the real codex pin under a new task id": {
			config: "badreview/sluice-fixed.toml", task: "badreview/task-rerun.toml",
			want: smokeRound{
				Writer: claude, Reviewer: codex, Verify: [][]string{goTest},
				MaxAttempts: 2, TurnTimeoutSec: 600,
				ID: "fix-add-rerun", AllowedPaths: calcOnly, AllowRedBase: true,
			},
		},
		"load self round when built expects vet and test with a 900 second turn timeout": {
			config: "self/sluice.toml", task: "self/task.toml",
			want: smokeRound{
				Writer: codex, Reviewer: claude,
				Verify:      [][]string{{"go", "vet", "./..."}, goTest},
				MaxAttempts: 2, TurnTimeoutSec: 900,
				ID: "status-argv", AllowedPaths: []string{"cmd/sluice/**"},
			},
		},
		"load creds round with codex writing when built expects a task that refuses a red base": {
			config: "creds/sluice-codex-writes.toml", task: "creds/task-codex-writes.toml",
			want: smokeRound{
				Writer: codex, Reviewer: claude, Verify: [][]string{goTest},
				MaxAttempts: 1, TurnTimeoutSec: 600,
				ID: "creds-codex-writes", AllowedPaths: calcOnly,
			},
		},
		"load creds round with claude writing when built expects a task that refuses a red base": {
			config: "creds/sluice-claude-writes.toml", task: "creds/task-claude-writes.toml",
			want: smokeRound{
				Writer: claude, Reviewer: codex, Verify: [][]string{goTest},
				MaxAttempts: 1, TurnTimeoutSec: 600,
				ID: "creds-claude-writes", AllowedPaths: calcOnly,
			},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.LoadConfig(filepath.Join(root, tc.config))
			if err != nil {
				t.Fatal(err)
			}
			task, err := config.LoadTask(filepath.Join(root, tc.task))
			if err != nil {
				t.Fatal(err)
			}
			if cfg.AllowSameVendor || cfg.AllowUnsandboxed {
				t.Errorf("allow_same_vendor = %t, allow_unsandboxed = %t; want both unset", cfg.AllowSameVendor, cfg.AllowUnsandboxed)
			}
			got := smokeRound{
				Writer: cfg.Writer, Reviewer: cfg.Reviewer, Verify: cfg.Verify,
				MaxAttempts: cfg.MaxAttempts, TurnTimeoutSec: cfg.TurnTimeoutSec,
				ID: task.ID, AllowedPaths: task.AllowedPaths, AllowRedBase: task.AllowRedBase,
				WriterSleeps: strings.Contains(task.Goal, "`sleep "+smokeHoldSec+"`"),
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("round (-want +got):\n%s", diff)
			}
		})
	}
}

func TestSmokeSetup_RepositoriesStartRed(t *testing.T) {
	t.Parallel()
	root, _ := runSmokeSetup(t)

	// wantFail lists, per verify command of the round's config, whether it
	// must fail on the committed base.
	tests := map[string]struct {
		round, config string
		wantFail      []bool
	}{
		"run live checks on the base when built expects the test and the changelog check to fail": {
			round: "live", config: "sluice.toml", wantFail: []bool{true, true},
		},
		"run ctrlc checks on the base when built expects the test to fail and the gate to pass without holding": {
			round: "ctrlc", config: "sluice.toml", wantFail: []bool{true, false},
		},
		"run badreview checks on the base when built expects the test to fail": {
			round: "badreview", config: "sluice.toml", wantFail: []bool{true},
		},
		"run creds checks on the base when built expects the test to fail": {
			round: "creds", config: "sluice-codex-writes.toml", wantFail: []bool{true},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg, err := config.LoadConfig(filepath.Join(root, tc.round, tc.config))
			if err != nil {
				t.Fatal(err)
			}
			if len(cfg.Verify) != len(tc.wantFail) {
				t.Fatalf("got %d verify commands, want %d", len(cfg.Verify), len(tc.wantFail))
			}
			repo := filepath.Join(root, tc.round, "repo")
			for i, argv := range cfg.Verify {
				cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...) //nolint:gosec // G204: argv comes from the config setup.sh just wrote
				cmd.Dir = repo
				cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
				out, err := cmd.CombinedOutput()
				_, exited := errors.AsType[*exec.ExitError](err)
				if err != nil && !exited {
					t.Fatalf("%q did not run: %v", argv, err)
				}
				if failed := err != nil; failed != tc.wantFail[i] {
					t.Errorf("%q failed = %t, want %t\n%s", argv, failed, tc.wantFail[i], out)
				}
				if strings.Contains(string(out), "holding") {
					t.Errorf("%q held on a red base:\n%s", argv, out)
				}
			}
		})
	}
}

func TestSmokeSetup_SelfRoundClonesSourceHead(t *testing.T) {
	t.Parallel()
	root, _ := runSmokeSetup(t)
	repo := filepath.Join(root, "self", "repo")

	want := smokeClone{
		Head:    gitOutput(t, filepath.Join("..", ".."), "rev-parse", "HEAD"),
		Branch:  "main",
		Remotes: "",
		Status:  "",
	}
	got := smokeClone{
		Head:    gitOutput(t, repo, "rev-parse", "HEAD"),
		Branch:  gitOutput(t, repo, "symbolic-ref", "--short", "HEAD"),
		Remotes: gitOutput(t, repo, "remote"),
		Status:  gitOutput(t, repo, "status", "--porcelain"),
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("self clone (-want +got):\n%s", diff)
	}
}

// smokeClone is what the self round's clone must look like before a run: on
// a local main at the source's HEAD, clean, and with no remote to push to.
type smokeClone struct {
	Head, Branch, Remotes, Status string
}

func TestSmokeSetup_RerunResetsDirectory(t *testing.T) {
	t.Parallel()
	root, bins := runSmokeSetup(t)
	stale := filepath.Join(root, "live", "stale.txt")
	if err := os.WriteFile(stale, []byte("left by an earlier run\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	runSetupScript(t, root, bins)

	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stat %s after rerun: err = %v, want not exist", stale, err)
	}
	if _, err := config.LoadConfig(filepath.Join(root, "live", "sluice.toml")); err != nil {
		t.Errorf("live config after rerun: %v", err)
	}
}

func TestSmokeSetup_RerunSparesEnclosingRepositoryWorktrees(t *testing.T) {
	t.Parallel()
	outer, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitOutput(t, outer, "init", "-q", "-b", "main")
	gitOutput(t, outer, "-c", "user.name=test", "-c", "user.email=test@localhost", "-c", "commit.gpgsign=false",
		"commit", "-q", "--allow-empty", "-m", "outer")
	linkedParent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(linkedParent, "outer-linked")
	gitOutput(t, outer, "worktree", "add", "-q", "-b", "outer-linked", linked)

	root := filepath.Join(outer, "smoke")
	if err := os.Mkdir(root, 0o750); err != nil {
		t.Fatal(err)
	}
	bins := fakeBins(t)
	runSetupScript(t, root, bins)
	// An interrupted setup can leave a round whose repo/.git is not a valid
	// git directory; git then resolves repo/ to the enclosing repository.
	if err := os.MkdirAll(filepath.Join(root, "stray", "repo", ".git"), 0o750); err != nil {
		t.Fatal(err)
	}

	runSetupScript(t, root, bins)

	if _, err := os.Stat(linked); err != nil {
		t.Errorf("stat enclosing repository's linked worktree after rerun: %v", err)
	}
	if got := gitOutput(t, outer, "worktree", "list", "--porcelain"); !strings.Contains(got, "worktree "+linked) {
		t.Errorf("enclosing repository's worktree list after rerun lacks %s:\n%s", linked, got)
	}
}

func TestSmokeSetup_RefusesUnmarkedDirectory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	keep := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(keep, []byte("not the smoke test's\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := smokeCommand(t, dir, fakeBins(t))
	out, err := cmd.CombinedOutput()

	if exitErr, ok := errors.AsType[*exec.ExitError](err); !ok || exitErr.ExitCode() != 2 {
		t.Errorf("setup.sh into a non-empty unmarked directory: err = %v, want exit 2\n%s", err, out)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("stat %s after refused setup: %v", keep, err)
	}
}

// smokeBins holds the fake binary paths passed to setup.sh. None exists:
// setup.sh writes them into configs and never runs them.
type smokeBins struct{ sluice, codex, claude string }

func fakeBins(t *testing.T) smokeBins {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "no-such-bin")
	return smokeBins{
		sluice: filepath.Join(dir, "sluice"),
		codex:  filepath.Join(dir, "codex"),
		claude: filepath.Join(dir, "claude"),
	}
}

// runSmokeSetup builds every round into a fresh temporary directory and
// returns that directory.
func runSmokeSetup(t *testing.T) (root string, bins smokeBins) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bins = fakeBins(t)
	runSetupScript(t, root, bins)
	return root, bins
}

func runSetupScript(t *testing.T, root string, bins smokeBins) {
	t.Helper()
	if out, err := smokeCommand(t, root, bins).CombinedOutput(); err != nil {
		t.Fatalf("setup.sh %s: %v\n%s", root, err, out)
	}
}

// smokeCommand runs setup.sh with the operator's SMOKE_* and GIT_* variables
// removed and an empty global git config, so the build needs no git identity.
func smokeCommand(t *testing.T, root string, bins smokeBins) *exec.Cmd {
	t.Helper()
	readSmokeScripts(t)
	emptyConfig := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(emptyConfig, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "SMOKE_") && !strings.HasPrefix(kv, "GIT_") {
			env = append(env, kv)
		}
	}
	env = append(env,
		"GIT_CONFIG_GLOBAL="+emptyConfig,
		"GIT_CONFIG_NOSYSTEM=1",
		"SMOKE_SLUICE="+bins.sluice,
		"SMOKE_CODEX="+bins.codex,
		"SMOKE_CLAUDE="+bins.claude,
		"SMOKE_HOLD_SEC="+smokeHoldSec,
	)
	cmd := exec.CommandContext(t.Context(), "sh", filepath.Join("..", "..", "testdata", "smoke", "setup.sh"), root)
	cmd.Env = env
	return cmd
}

// readSmokeScripts reads every script these tests reach through sh, so that
// go test's cache, which tracks only files the test process opens, reruns
// the tests when a script changes.
func readSmokeScripts(t *testing.T) {
	t.Helper()
	for _, name := range []string{"setup.sh", "lib.sh", "creds-check.sh", "watch.sh"} {
		if _, err := os.ReadFile(filepath.Join("..", "..", "testdata", "smoke", name)); err != nil {
			t.Fatal(err)
		}
	}
}

func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		t.Fatalf("git %v in %s: %v", args, dir, err)
	}
	return strings.TrimSpace(string(out))
}
