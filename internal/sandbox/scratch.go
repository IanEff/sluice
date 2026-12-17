package sandbox

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Scratch is a throwaway directory tree that stands in for the operator's
// home, temp, cache, and config directories during one confined run. Its
// [Scratch.Root] is the only place a confined child needs to write outside
// the worktree. The caller owns removal via [Scratch.Remove].
type Scratch struct {
	// Root is the canonical (symlink-free) absolute path of the tree.
	Root string
	// Home replaces HOME, so tools that write dotfiles write them here.
	Home string
	// Tmp replaces TMPDIR.
	Tmp string
	// GoCache replaces GOCACHE. It starts empty on every run — a cache shared
	// with the agent would let it plant cached build or test results that a
	// later verify run trusts.
	GoCache string
}

// NewScratch creates a fresh [Scratch] under the system temp directory.
func NewScratch() (*Scratch, error) {
	raw, err := os.MkdirTemp("", "sluice-run-*")
	if err != nil {
		return nil, fmt.Errorf("create scratch dir: %w", err)
	}
	root, err := filepath.EvalSymlinks(raw)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("resolve scratch dir: %w", err), os.RemoveAll(raw))
	}
	s := &Scratch{
		Root:    root,
		Home:    filepath.Join(root, "home"),
		Tmp:     filepath.Join(root, "tmp"),
		GoCache: filepath.Join(root, "gocache"),
	}
	for _, dir := range []string{s.Home, s.Tmp, s.GoCache, s.xdg("config"), s.xdg("cache"), s.xdg("data"), s.xdg("state")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, errors.Join(fmt.Errorf("create scratch dir: %w", err), s.Remove())
		}
	}
	return s, nil
}

// Env returns environ with every home-, temp-, and cache-locating variable
// pointed into s. GOMODCACHE and GOENV keep resolving to the operator's real
// module cache and go env file, which stay readable but not writable, so a
// confined go command reuses downloaded modules but cannot add new ones.
// GIT_OPTIONAL_LOCKS=0 stops read-only git commands from taking index locks
// in the git directory, which the sandbox leaves read-only.
func (s *Scratch) Env(environ []string) []string {
	host := envMap(environ)
	return OverrideEnv(environ,
		"HOME="+s.Home,
		"TMPDIR="+s.Tmp,
		"XDG_CONFIG_HOME="+s.xdg("config"),
		"XDG_CACHE_HOME="+s.xdg("cache"),
		"XDG_DATA_HOME="+s.xdg("data"),
		"XDG_STATE_HOME="+s.xdg("state"),
		"GOCACHE="+s.GoCache,
		"GOPATH="+filepath.Join(s.Root, "gopath"),
		"GOMODCACHE="+hostGoModCache(host),
		"GOENV="+hostGoEnvFile(host),
		"GIT_OPTIONAL_LOCKS=0",
	)
}

// Remove deletes the whole tree.
func (s *Scratch) Remove() error {
	return os.RemoveAll(s.Root)
}

func (s *Scratch) xdg(kind string) string {
	return filepath.Join(s.Root, "xdg", kind)
}

// BaseEnv filters environ ("KEY=VALUE" entries) down to the variables any
// confined or unconfined child legitimately needs: PATH, locale, terminal,
// user identity, the home/temp/XDG locators, and Go toolchain settings. Every
// credential, agent socket, and vendor variable is dropped.
func BaseEnv(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, entry := range environ {
		key, _, ok := strings.Cut(entry, "=")
		if ok && KeepBaseEnvKey(key) {
			out = append(out, entry)
		}
	}
	return out
}

// KeepBaseEnvKey reports whether key belongs to the [BaseEnv] allowlist.
func KeepBaseEnvKey(key string) bool {
	switch key {
	case "PATH", "HOME", "TMPDIR", "USER", "TERM", "LANG",
		"GOPATH", "GOMODCACHE", "GOCACHE", "GOENV", "GOFLAGS", "GOTOOLCHAIN",
		"GOPROXY", "GOPRIVATE", "GONOPROXY", "GONOSUMDB", "GOSUMDB":
		return true
	default:
		return strings.HasPrefix(key, "LC_") || strings.HasPrefix(key, "XDG_")
	}
}

// OverrideEnv returns environ with every key named in overrides ("KEY=VALUE")
// removed and the overrides appended in order.
func OverrideEnv(environ []string, overrides ...string) []string {
	drop := make(map[string]bool, len(overrides))
	for _, o := range overrides {
		key, _, _ := strings.Cut(o, "=")
		drop[key] = true
	}
	out := make([]string, 0, len(environ)+len(overrides))
	for _, entry := range environ {
		key, _, _ := strings.Cut(entry, "=")
		if !drop[key] {
			out = append(out, entry)
		}
	}
	return append(out, overrides...)
}

func envMap(environ []string) map[string]string {
	m := make(map[string]string, len(environ))
	for _, entry := range environ {
		if key, val, ok := strings.Cut(entry, "="); ok {
			m[key] = val
		}
	}
	return m
}

// hostGoModCache mirrors the go command's GOMODCACHE default: the first
// GOPATH entry plus pkg/mod, where GOPATH defaults to $HOME/go.
func hostGoModCache(host map[string]string) string {
	if v := host["GOMODCACHE"]; v != "" {
		return v
	}
	gopath := filepath.Join(host["HOME"], "go")
	if v := host["GOPATH"]; v != "" {
		gopath = filepath.SplitList(v)[0]
	}
	return filepath.Join(gopath, "pkg", "mod")
}

// hostGoEnvFile mirrors the go command's GOENV default under
// os.UserConfigDir, computed from the host HOME and XDG_CONFIG_HOME rather
// than this process's environment.
func hostGoEnvFile(host map[string]string) string {
	if v := host["GOENV"]; v != "" {
		return v
	}
	if runtime.GOOS == "darwin" {
		return filepath.Join(host["HOME"], "Library", "Application Support", "go", "env")
	}
	if v := host["XDG_CONFIG_HOME"]; v != "" {
		return filepath.Join(v, "go", "env")
	}
	return filepath.Join(host["HOME"], ".config", "go", "env")
}
