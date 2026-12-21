package sandbox_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/ianeff/sluice/internal/sandbox"
)

func TestScratchEnv_PointsLocatorsIntoScratchAndKeepsHostModuleCache(t *testing.T) {
	t.Parallel()

	s, err := sandbox.NewScratch()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Remove(); err != nil {
			t.Errorf("Remove() err: %v", err)
		}
	})

	goEnv := "/home/dev/.config/go/env"
	if runtime.GOOS == "darwin" {
		goEnv = "/home/dev/Library/Application Support/go/env"
	}
	got := s.Env([]string{"PATH=/bin", "HOME=/home/dev", "GOPATH=/home/dev/gp:/other", "TMPDIR=/tmp"})
	want := []string{
		"PATH=/bin",
		"HOME=" + s.Home,
		"TMPDIR=" + s.Tmp,
		"XDG_CONFIG_HOME=" + filepath.Join(s.Root, "xdg", "config"),
		"XDG_CACHE_HOME=" + filepath.Join(s.Root, "xdg", "cache"),
		"XDG_DATA_HOME=" + filepath.Join(s.Root, "xdg", "data"),
		"XDG_STATE_HOME=" + filepath.Join(s.Root, "xdg", "state"),
		"GOCACHE=" + s.GoCache,
		"GOPATH=" + filepath.Join(s.Root, "gopath"),
		"GOMODCACHE=/home/dev/gp/pkg/mod",
		"GOENV=" + goEnv,
		"GIT_OPTIONAL_LOCKS=0",
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("Env() mismatch (-want +got):\n%s", diff)
	}
	for _, dir := range []string{s.Home, s.Tmp, s.GoCache} {
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			t.Errorf("scratch dir %q not created: %v", dir, err)
		}
	}
}

// TestScratchEnv_KernelSandboxGoBuild pins that a confined writer can build a
// committed Go module with [sandbox.Scratch.Env] while the host module cache
// stays unwritable. The go command stamps the main module's version from git
// and tries to record it in the module cache; the sandbox refuses that write
// and the go command only warns ("go: writing stat cache").
func TestScratchEnv_KernelSandboxGoBuild(t *testing.T) {
	t.Parallel()

	sb := requireSandbox(t)
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	wt := canonDir(t)
	modCache := canonDir(t)
	writeTestFile(t, filepath.Join(wt, "go.mod"), "module example.com/app\n\ngo 1.26\n")
	writeTestFile(t, filepath.Join(wt, "main.go"), "package main\n\nfunc main() {}\n")
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "-A"},
		{"-c", "user.name=test", "-c", "user.email=test@localhost", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "initial"},
	} {
		if out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", wt}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	s, err := sandbox.NewScratch()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Remove(); err != nil {
			t.Errorf("Remove() err: %v", err)
		}
	})
	env := s.Env(sandbox.OverrideEnv(os.Environ(), "GOMODCACHE="+modCache, "GOFLAGS=", "GOTOOLCHAIN=local", "GOPROXY=off"))
	writer := sandbox.Policy{
		WritablePaths: []string{s.Root, wt},
		ReadOnlyPaths: []string{filepath.Join(wt, ".git")},
	}
	run := func(t *testing.T, bin string, args ...string) ([]byte, error) {
		t.Helper()
		wrapped, wrappedArgs, cleanup, err := sb.Wrap(writer, bin, args)
		if err != nil {
			t.Fatalf("Wrap() err: %v", err)
		}
		defer func() {
			if err := cleanup(); err != nil {
				t.Errorf("cleanup() err: %v", err)
			}
		}()
		cmd := exec.CommandContext(t.Context(), wrapped, wrappedArgs...)
		cmd.Dir, cmd.Env = wt, env
		return cmd.CombinedOutput()
	}

	t.Run("go build when the host module cache is unwritable exits 0 and leaves the cache empty", func(t *testing.T) {
		out, err := run(t, goBin, "build", "-o", filepath.Join("bin", "app"), ".")
		if err != nil {
			t.Fatalf("confined go build failed: %v\n%s", err, out)
		}
		t.Logf("confined go build output: %q", out)
		if _, err := os.Stat(filepath.Join(wt, "bin", "app")); err != nil {
			t.Errorf("built binary missing: %v", err)
		}
		if entries, err := os.ReadDir(modCache); err != nil || len(entries) != 0 {
			t.Errorf("host module cache = %v (err %v), want it empty", entries, err)
		}
	})

	t.Run("write when the target is the host module cache is refused", func(t *testing.T) {
		if out, err := run(t, "/bin/sh", "-c", `echo x > "$GOMODCACHE/planted"`); err == nil {
			t.Errorf("expected the kernel sandbox to refuse a module cache write; output: %q", out)
		}
	})
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestScratchRemove_DeletesTree(t *testing.T) {
	t.Parallel()

	s, err := sandbox.NewScratch()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Remove(); err != nil {
		t.Fatalf("Remove() unexpected err: %v", err)
	}
	if _, err := os.Stat(s.Root); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("scratch root still exists: err=%v", err)
	}
}

func TestBaseEnv_DropsCredentialsAndKeepsToolchain(t *testing.T) {
	t.Parallel()

	got := sandbox.BaseEnv([]string{
		"PATH=/bin", "HOME=/h", "LC_ALL=C", "XDG_CONFIG_HOME=/h/.config", "GOFLAGS=-mod=mod",
		"SSH_AUTH_SOCK=/tmp/agent", "ANTHROPIC_API_KEY=sk", "OPENAI_API_KEY=sk", "AWS_SECRET_ACCESS_KEY=x", "GITHUB_TOKEN=t",
		"malformed",
	})
	want := []string{"PATH=/bin", "HOME=/h", "LC_ALL=C", "XDG_CONFIG_HOME=/h/.config", "GOFLAGS=-mod=mod"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("BaseEnv() mismatch (-want +got):\n%s", diff)
	}
}

func TestOverrideEnv_ReplacesNamedKeysInOrder(t *testing.T) {
	t.Parallel()

	got := sandbox.OverrideEnv([]string{"A=1", "B=2", "A=3", "C=4"}, "A=9", "D=5")
	want := []string{"B=2", "C=4", "A=9", "D=5"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("OverrideEnv() mismatch (-want +got):\n%s", diff)
	}
}
