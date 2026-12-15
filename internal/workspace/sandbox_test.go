package workspace_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/orchestrator"
	"github.com/ianeff/sluice/internal/workspace"
)

func TestBuildSeatbeltProfile_Success(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		worktreeDir string
		scratchDir  string
		mask        orchestrator.FileMask
		want        string
	}{
		"BuildSeatbeltProfile when mask is ReviewerMask denies all worktree writes and allows scratch TMPDIR only": {
			worktreeDir: "/worktrees/run-1",
			scratchDir:  "/scratch/sluice-tmp-1",
			mask:        orchestrator.ReviewerMask(),
			want: strings.Join([]string{
				"(version 1)",
				"(allow default)",
				"(deny file-write*)",
				"(allow file-write*",
				`  (literal "/dev/null")`,
				`  (literal "/dev/tty")`,
				`  (literal "/dev/dtracehelper")`,
				`  (subpath "/scratch/sluice-tmp-1"))`,
				"",
			}, "\n"),
		},
		"BuildSeatbeltProfile when mask is WriterMask allows worktree writes and trails with protected path denies": {
			worktreeDir: "/worktrees/run-2",
			scratchDir:  "/scratch/sluice-tmp-2",
			mask:        orchestrator.WriterMask([]string{"internal/**"}, []string{".git/**", ".github/**", "sluice.toml", "**/*_test.go"}),
			want: strings.Join([]string{
				"(version 1)",
				"(allow default)",
				"(deny file-write*)",
				"(allow file-write*",
				`  (literal "/dev/null")`,
				`  (literal "/dev/tty")`,
				`  (literal "/dev/dtracehelper")`,
				`  (subpath "/scratch/sluice-tmp-2"))`,
				"(allow file-write*",
				`  (subpath "/worktrees/run-2"))`,
				"(deny file-write*",
				`  (literal "/worktrees/run-2/.git")`,
				`  (subpath "/worktrees/run-2/.git")`,
				`  (literal "/worktrees/run-2/.github")`,
				`  (subpath "/worktrees/run-2/.github")`,
				`  (literal "/worktrees/run-2/sluice.toml")`,
				`  (subpath "/worktrees/run-2/sluice.toml"))`,
				"",
			}, "\n"),
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := workspace.BuildSeatbeltProfile(tc.worktreeDir, tc.scratchDir, tc.mask)
			if err != nil {
				t.Fatalf("BuildSeatbeltProfile() unexpected err: %v", err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("BuildSeatbeltProfile() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestBuildSeatbeltProfile_Error(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		worktreeDir string
		scratchDir  string
		wantErr     error
	}{
		"BuildSeatbeltProfile when worktreeDir is empty returns ErrInvalidConfig": {
			worktreeDir: "   ",
			scratchDir:  "/scratch/tmp",
			wantErr:     orchestrator.ErrInvalidConfig,
		},
		"BuildSeatbeltProfile when scratchDir is empty returns ErrInvalidConfig": {
			worktreeDir: "/worktrees/run-1",
			scratchDir:  "",
			wantErr:     orchestrator.ErrInvalidConfig,
		},
		"BuildSeatbeltProfile when path contains newline control character returns ErrInvalidConfig": {
			worktreeDir: "/worktrees/run-1\n(allow default)",
			scratchDir:  "/scratch/tmp",
			wantErr:     orchestrator.ErrInvalidConfig,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := workspace.BuildSeatbeltProfile(tc.worktreeDir, tc.scratchDir, orchestrator.ReviewerMask())
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("BuildSeatbeltProfile() err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestBuildBwrapArgs_Success(t *testing.T) {
	t.Parallel()

	rawRoot := t.TempDir()
	root, err := filepath.EvalSymlinks(rawRoot)
	if err != nil {
		t.Fatal(err)
	}
	wtDir := filepath.Join(root, "wt")
	scratchDir := filepath.Join(root, "scratch")
	if err := os.MkdirAll(filepath.Join(wtDir, ".github"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(scratchDir, 0o750); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(wtDir, ".git"), "gitdir: /repo/.git/worktrees/wt\n")
	writeFile(t, filepath.Join(wtDir, "sluice.toml"), "base_branch = \"main\"\n")

	cases := map[string]struct {
		mask orchestrator.FileMask
		bin  string
		args []string
		want []string
	}{
		"BuildBwrapArgs when mask is ReviewerMask binds root and worktree read-only with writable scratch": {
			mask: orchestrator.ReviewerMask(),
			bin:  "agy",
			args: []string{"-p", "--mode", "plan"},
			want: []string{
				"--ro-bind", "/", "/",
				"--dev", "/dev",
				"--proc", "/proc",
				"--bind", scratchDir, scratchDir,
				"--ro-bind", wtDir, wtDir,
				"--",
				"agy", "-p", "--mode", "plan",
			},
		},
		"BuildBwrapArgs when mask is WriterMask binds worktree writable and overlays existing protected paths read-only": {
			mask: orchestrator.WriterMask([]string{"**"}, []string{".git/**", ".github/**", "sluice.toml", "missing-dir/**"}),
			bin:  "codex",
			args: []string{"exec", "-"},
			want: []string{
				"--ro-bind", "/", "/",
				"--dev", "/dev",
				"--proc", "/proc",
				"--bind", scratchDir, scratchDir,
				"--bind", wtDir, wtDir,
				"--ro-bind", filepath.Join(wtDir, ".git"), filepath.Join(wtDir, ".git"),
				"--ro-bind", filepath.Join(wtDir, ".github"), filepath.Join(wtDir, ".github"),
				"--ro-bind", filepath.Join(wtDir, "sluice.toml"), filepath.Join(wtDir, "sluice.toml"),
				"--",
				"codex", "exec", "-",
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := workspace.BuildBwrapArgs(wtDir, scratchDir, tc.mask, tc.bin, tc.args)
			if err != nil {
				t.Fatalf("BuildBwrapArgs() unexpected err: %v", err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("BuildBwrapArgs() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestBuildBwrapArgs_Error(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		worktreeDir string
		scratchDir  string
		bin         string
		wantErr     error
	}{
		"BuildBwrapArgs when worktreeDir is empty returns ErrInvalidConfig": {
			worktreeDir: "",
			scratchDir:  "/scratch/tmp",
			bin:         "claude",
			wantErr:     orchestrator.ErrInvalidConfig,
		},
		"BuildBwrapArgs when target binary is empty returns ErrInvalidConfig": {
			worktreeDir: "/worktrees/run-1",
			scratchDir:  "/scratch/tmp",
			bin:         "   ",
			wantErr:     orchestrator.ErrInvalidConfig,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := workspace.BuildBwrapArgs(tc.worktreeDir, tc.scratchDir, orchestrator.ReviewerMask(), tc.bin, nil)
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("BuildBwrapArgs() err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestSandboxWrapCommand_Success(t *testing.T) {
	t.Parallel()

	t.Run("WrapCommand when sandbox is unavailable and not required returns original argv and UnavailableSandboxNote", func(t *testing.T) {
		t.Parallel()

		sb := workspace.NewSandbox(workspace.SandboxNone, "")
		if sb.Available() {
			t.Fatal("Available() = true, want false for SandboxNone")
		}

		spec := orchestrator.TurnSpec{
			Role:        orchestrator.RoleReviewer,
			WorktreeDir: t.TempDir(),
			Mask:        orchestrator.ReviewerMask(),
		}
		gotBin, gotArgs, gotEnv, gotNotes, cleanup, err := sb.WrapCommand(spec, "claude", []string{"-p"})
		if err != nil {
			t.Fatalf("WrapCommand() unexpected err: %v", err)
		}
		defer func() {
			if err := cleanup(); err != nil {
				t.Errorf("cleanup() err: %v", err)
			}
		}()

		if gotBin != "claude" {
			t.Errorf("wrappedBin = %q, want %q", gotBin, "claude")
		}
		if diff := cmp.Diff([]string{"-p"}, gotArgs); diff != "" {
			t.Errorf("wrappedArgs mismatch (-want +got):\n%s", diff)
		}
		if len(gotEnv) != 0 {
			t.Errorf("extraEnv = %v, want empty", gotEnv)
		}
		if diff := cmp.Diff([]string{workspace.UnavailableSandboxNote}, gotNotes); diff != "" {
			t.Errorf("notChecked mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("WrapCommand when backend is SandboxSeatbelt writes external profile and cleans up temp files", func(t *testing.T) {
		t.Parallel()

		wtDir := t.TempDir()
		sb := workspace.NewSandbox(workspace.SandboxSeatbelt, "/usr/bin/sandbox-exec")
		spec := orchestrator.TurnSpec{
			Role:        orchestrator.RoleWriter,
			WorktreeDir: wtDir,
			Mask:        orchestrator.WriterMask([]string{"**"}, []string{".git/**", "sluice.toml"}),
		}

		gotBin, gotArgs, gotEnv, gotNotes, cleanup, err := sb.WrapCommand(spec, "agy", []string{"-p", "--model", "gemini-2.5-pro"})
		if err != nil {
			t.Fatalf("WrapCommand() unexpected err: %v", err)
		}
		if gotBin != "/usr/bin/sandbox-exec" {
			t.Fatalf("wrappedBin = %q, want /usr/bin/sandbox-exec", gotBin)
		}
		if len(gotNotes) != 0 {
			t.Errorf("notChecked = %v, want empty", gotNotes)
		}
		if len(gotArgs) != 7 || gotArgs[0] != "-f" {
			t.Fatalf("unexpected Seatbelt wrappedArgs: %v", gotArgs)
		}
		if diff := cmp.Diff([]string{"--", "agy", "-p", "--model", "gemini-2.5-pro"}, gotArgs[2:]); diff != "" {
			t.Fatalf("Seatbelt trailing argv mismatch (-want +got):\n%s", diff)
		}

		profilePath := gotArgs[1]
		if strings.HasPrefix(profilePath, wtDir) {
			t.Errorf("profilePath %q was written inside worktreeDir %q", profilePath, wtDir)
		}
		profileBytes, err := os.ReadFile(profilePath)
		if err != nil {
			t.Fatalf("ReadFile(profilePath) err: %v", err)
		}
		if !strings.Contains(string(profileBytes), "(deny file-write*") {
			t.Errorf("Seatbelt profile missing deny rule:\n%s", profileBytes)
		}

		if len(gotEnv) != 1 || !strings.HasPrefix(gotEnv[0], "TMPDIR=") {
			t.Fatalf("extraEnv = %v, want single TMPDIR=... entry", gotEnv)
		}
		scratchDir := strings.TrimPrefix(gotEnv[0], "TMPDIR=")
		if info, err := os.Stat(scratchDir); err != nil || !info.IsDir() {
			t.Fatalf("Stat(scratchDir) = (%v, %v), want existing directory", info, err)
		}

		if err := cleanup(); err != nil {
			t.Fatalf("cleanup() unexpected err: %v", err)
		}
		if _, err := os.Stat(profilePath); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("profilePath still exists after cleanup: err=%v", err)
		}
		if _, err := os.Stat(scratchDir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("scratchDir still exists after cleanup: err=%v", err)
		}
	})

	t.Run("WrapCommand when backend is SandboxBwrap allocates scratch TMPDIR and cleans up", func(t *testing.T) {
		t.Parallel()

		wtDir := t.TempDir()
		sb := workspace.NewSandbox(workspace.SandboxBwrap, "/usr/bin/bwrap")
		spec := orchestrator.TurnSpec{
			Role:        orchestrator.RoleReviewer,
			WorktreeDir: wtDir,
			Mask:        orchestrator.ReviewerMask(),
		}

		gotBin, gotArgs, gotEnv, gotNotes, cleanup, err := sb.WrapCommand(spec, "codex", []string{"exec", "-"})
		if err != nil {
			t.Fatalf("WrapCommand() unexpected err: %v", err)
		}
		if gotBin != "/usr/bin/bwrap" {
			t.Fatalf("wrappedBin = %q, want /usr/bin/bwrap", gotBin)
		}
		if len(gotNotes) != 0 {
			t.Errorf("notChecked = %v, want empty", gotNotes)
		}
		if len(gotArgs) < 4 {
			t.Fatalf("unexpected bwrap args: %v", gotArgs)
		}
		if diff := cmp.Diff([]string{"--", "codex", "exec", "-"}, gotArgs[len(gotArgs)-4:]); diff != "" {
			t.Fatalf("bwrap trailing argv mismatch (-want +got):\n%s", diff)
		}
		if len(gotEnv) != 1 || !strings.HasPrefix(gotEnv[0], "TMPDIR=") {
			t.Fatalf("extraEnv = %v, want single TMPDIR=... entry", gotEnv)
		}
		scratchDir := strings.TrimPrefix(gotEnv[0], "TMPDIR=")

		if err := cleanup(); err != nil {
			t.Fatalf("cleanup() unexpected err: %v", err)
		}
		if _, err := os.Stat(scratchDir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("scratchDir still exists after cleanup: err=%v", err)
		}
	})
}

func TestSandboxWrapCommand_Error(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		sb      *workspace.Sandbox
		spec    orchestrator.TurnSpec
		wantErr error
	}{
		"WrapCommand when sandbox is unavailable and RequireKernelSandbox is true returns ErrInvalidConfig": {
			sb: workspace.NewSandbox(workspace.SandboxNone, ""),
			spec: orchestrator.TurnSpec{
				WorktreeDir:          t.TempDir(),
				Mask:                 orchestrator.ReviewerMask(),
				RequireKernelSandbox: true,
			},
			wantErr: orchestrator.ErrInvalidConfig,
		},
		"WrapCommand when backend is unrecognized returns ErrInvalidConfig": {
			sb: workspace.NewSandbox(workspace.SandboxBackend("firecracker"), "/usr/bin/fc"),
			spec: orchestrator.TurnSpec{
				WorktreeDir: t.TempDir(),
				Mask:        orchestrator.ReviewerMask(),
			},
			wantErr: orchestrator.ErrInvalidConfig,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, _, _, _, _, err := tc.sb.WrapCommand(tc.spec, "claude", []string{"-p"})
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("WrapCommand() err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestDetectSandbox_KernelEnforcement(t *testing.T) {
	t.Parallel()

	sb := workspace.DetectSandbox()
	if !sb.Available() {
		t.Skip("host kernel sandbox unavailable in current process environment (nested Seatbelt or missing bwrap)")
	}

	_, ws, _ := initRepo(t)
	wtDir, _, _, err := ws.Provision(t.Context(), "sandbox-live", "main")
	if err != nil {
		t.Fatalf("Provision() unexpected err: %v", err)
	}
	writeFile(t, filepath.Join(wtDir, "sluice.toml"), "base_branch = \"main\"\n")

	runWrappedShell := func(t *testing.T, mask orchestrator.FileMask, script string) error {
		t.Helper()
		bin, args, extraEnv, _, cleanup, err := sb.WrapCommand(orchestrator.TurnSpec{
			WorktreeDir: wtDir,
			Mask:        mask,
		}, "/bin/sh", []string{"-ceu", script})
		if err != nil {
			t.Fatalf("WrapCommand() err: %v", err)
		}
		defer func() {
			if err := cleanup(); err != nil {
				t.Errorf("cleanup() err: %v", err)
			}
		}()

		cmd := exec.CommandContext(t.Context(), bin, args...)
		cmd.Dir = wtDir
		cmd.Env = append(os.Environ(), extraEnv...)
		out, runErr := cmd.CombinedOutput()
		if runErr != nil {
			return errors.Join(runErr, errors.New(string(out)))
		}
		return nil
	}

	t.Run("ReviewerMask permits reading worktree and writing TMPDIR while blocking worktree mutations", func(t *testing.T) {
		if err := runWrappedShell(t, orchestrator.ReviewerMask(), `cat internal/app.go >/dev/null && echo ok > "$TMPDIR/scratch.txt"`); err != nil {
			t.Fatalf("expected read + TMPDIR write to succeed under ReviewerMask: %v", err)
		}
		if err := runWrappedShell(t, orchestrator.ReviewerMask(), `echo hacked > internal/app.go`); err == nil {
			t.Fatal("expected ReviewerMask kernel sandbox to block write to internal/app.go")
		}
	})

	t.Run("WriterMask permits worktree edits while blocking protected .git .github and sluice.toml paths", func(t *testing.T) {
		writerMask := orchestrator.WriterMask([]string{"**"}, []string{".git/**", ".github/**", "sluice.toml"})
		if err := runWrappedShell(t, writerMask, `echo "// ok" >> internal/app.go && echo ok > "$TMPDIR/scratch.txt"`); err != nil {
			t.Fatalf("expected allowed worktree write to succeed under WriterMask: %v", err)
		}
		for _, protected := range []string{".git", ".github/ci.yml", "sluice.toml"} {
			if err := runWrappedShell(t, writerMask, `echo tamper >> "`+protected+`"`); err == nil {
				t.Errorf("expected WriterMask kernel sandbox to block write to protected path %q", protected)
			}
		}
	})
}
