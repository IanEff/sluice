package sandbox_test

import (
	"errors"
	"os"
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
