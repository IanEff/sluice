// Package config loads and validates TOML repository configuration and task
// definitions into pure [orchestrator] types.
package config

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/ianeff/sluice/internal/orchestrator"
)

// ResolveConfigPath returns override when non-empty, otherwise probes
// <repoRoot>/sluice.toml then <gitCommonDir>/sluice/sluice.toml.
func ResolveConfigPath(repoRoot, gitCommonDir, override string) (string, error) {
	if trimmed := strings.TrimSpace(override); trimmed != "" {
		if err := requireFile(trimmed); err != nil {
			return "", fmt.Errorf("config %q: %w: %w", trimmed, orchestrator.ErrInvalidConfig, err)
		}
		return trimmed, nil
	}

	candidates := []string{
		filepath.Join(repoRoot, "sluice.toml"),
		filepath.Join(gitCommonDir, "sluice", "sluice.toml"),
	}
	for _, p := range candidates {
		if err := requireFile(p); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("sluice.toml not found in %q or %q: %w",
		repoRoot, filepath.Join(gitCommonDir, "sluice"), orchestrator.ErrInvalidConfig)
}

// LoadConfig reads, decodes, applies defaults to, and validates a sluice.toml file.
func LoadConfig(path string) (orchestrator.Config, error) {
	//nolint:gosec // G304: operator-configured sluice.toml path
	f, err := os.Open(path)
	if err != nil {
		return orchestrator.Config{}, fmt.Errorf("open config %q: %w: %w", path, orchestrator.ErrInvalidConfig, err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			slog.Warn("close config file", "path", path, "err", closeErr)
		}
	}()
	return DecodeConfig(f)
}

// DecodeConfig decodes TOML from r into a defaulted and validated [orchestrator.Config],
// rejecting unknown keys with [orchestrator.ErrInvalidConfig]. The retired
// require_kernel_sandbox key gets its own error naming allow_unsandboxed.
func DecodeConfig(r io.Reader) (orchestrator.Config, error) {
	var cfg orchestrator.Config
	meta, err := toml.NewDecoder(r).Decode(&cfg)
	if err != nil {
		return orchestrator.Config{}, fmt.Errorf("decode config: %w: %w", orchestrator.ErrInvalidConfig, err)
	}
	if meta.IsDefined("require_kernel_sandbox") {
		return orchestrator.Config{}, fmt.Errorf("config key %q was replaced by %q: delete it, since the kernel sandbox is now required unless allow_unsandboxed = true: %w",
			"require_kernel_sandbox", "allow_unsandboxed", orchestrator.ErrInvalidConfig)
	}
	if undecoded := meta.Undecoded(); len(undecoded) > 0 {
		return orchestrator.Config{}, fmt.Errorf("unknown config key %q: %w", undecoded[0].String(), orchestrator.ErrInvalidConfig)
	}
	cfg = cfg.WithDefaults()
	if err := cfg.Validate(); err != nil {
		return orchestrator.Config{}, err
	}
	return cfg, nil
}

// LoadTask reads, decodes, applies defaults to, and validates a task TOML file.
func LoadTask(path string) (orchestrator.Task, error) {
	//nolint:gosec // G304: operator-supplied task TOML path
	f, err := os.Open(path)
	if err != nil {
		return orchestrator.Task{}, fmt.Errorf("open task %q: %w: %w", path, orchestrator.ErrInvalidTask, err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			slog.Warn("close task file", "path", path, "err", closeErr)
		}
	}()
	return DecodeTask(f)
}

// DecodeTask decodes TOML from r into a defaulted and validated [orchestrator.Task],
// rejecting unknown keys with [orchestrator.ErrInvalidTask].
func DecodeTask(r io.Reader) (orchestrator.Task, error) {
	var task orchestrator.Task
	meta, err := toml.NewDecoder(r).Decode(&task)
	if err != nil {
		return orchestrator.Task{}, fmt.Errorf("decode task: %w: %w", orchestrator.ErrInvalidTask, err)
	}
	if undecoded := meta.Undecoded(); len(undecoded) > 0 {
		return orchestrator.Task{}, fmt.Errorf("unknown task key %q: %w", undecoded[0].String(), orchestrator.ErrInvalidTask)
	}
	task = task.WithDefaults()
	if err := task.Validate(); err != nil {
		return orchestrator.Task{}, err
	}
	return task, nil
}

func requireFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return fmt.Errorf("%q is a directory: %w", path, errors.ErrUnsupported)
	}
	return nil
}
