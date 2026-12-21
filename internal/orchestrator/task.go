package orchestrator

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
)

var (
	ErrInvalidConfig = errors.New("invalid config")
	ErrUnpinnedModel = errors.New("unpinned or floating model identifier")
	ErrSameVendor    = errors.New("writer and reviewer must use different vendors")
	ErrInvalidTask   = errors.New("invalid task")

	// ErrVendorUnsupported is wrapped (alongside [ErrInvalidConfig]) when a pin
	// names a vendor this version refuses to run: "agy", whose adapter cannot
	// complete a turn yet. Run records that already name it still load.
	ErrVendorUnsupported = errors.New("vendor not supported in this version")
)

// AgentPin names the vendor CLI and pinned model for one role.
type AgentPin struct {
	Vendor string `toml:"vendor" json:"vendor"` // "claude" | "codex" | "fake"
	Model  string `toml:"model"  json:"model"`  // explicit model version; never "" or "*-latest"
	Binary string `toml:"binary,omitempty" json:"binary,omitempty"`
}

func (p AgentPin) Validate(role string) error {
	vendor := strings.ToLower(strings.TrimSpace(p.Vendor))
	switch vendor {
	case "claude", "codex", "fake":
	case "agy":
		return fmt.Errorf("%s vendor %q is not supported in this version; supported vendors are claude, codex and fake: %w: %w",
			role, p.Vendor, ErrVendorUnsupported, ErrInvalidConfig)
	default:
		return fmt.Errorf("%s vendor %q: %w", role, p.Vendor, ErrInvalidConfig)
	}

	model := strings.TrimSpace(p.Model)
	lower := strings.ToLower(model)
	switch {
	case model == "",
		lower == "latest",
		strings.HasSuffix(lower, "-latest"),
		strings.HasSuffix(lower, ":latest"),
		lower == "opus" || lower == "sonnet" || lower == "haiku" || lower == "pro" || lower == "flash" || lower == "default" || lower == "auto":
		return fmt.Errorf("%s model %q: %w", role, p.Model, ErrUnpinnedModel)
	}

	return nil
}

type Config struct {
	BaseBranch      string     `toml:"base_branch"       json:"base_branch"`
	Verify          [][]string `toml:"verify"            json:"verify"`
	Writer          AgentPin   `toml:"writer"            json:"writer"`
	Reviewer        AgentPin   `toml:"reviewer"          json:"reviewer"`
	AllowSameVendor bool       `toml:"allow_same_vendor" json:"allow_same_vendor,omitempty"`
	// AllowUnsandboxed lets live agent turns and the verify floor run without
	// the OS kernel sandbox when the host has none. The zero value refuses
	// them, so a missing sandbox stops the run instead of quietly dropping
	// isolation; an unsandboxed run records why in [Run.NotChecked].
	AllowUnsandboxed bool     `toml:"allow_unsandboxed" json:"allow_unsandboxed,omitempty"`
	SteeringFiles    []string `toml:"steering_files"    json:"steering_files"`
	ProtectedPaths   []string `toml:"protected_paths"   json:"protected_paths"`
	MaxAttempts      int      `toml:"max_attempts"      json:"max_attempts"`
	MaxNeedsHuman    int      `toml:"max_needs_human"   json:"max_needs_human"`
	TurnTimeoutSec   int      `toml:"turn_timeout_sec"  json:"turn_timeout_sec"`
}

func (c Config) WithDefaults() Config {
	if c.BaseBranch == "" {
		c.BaseBranch = "main"
	}
	if len(c.SteeringFiles) == 0 {
		c.SteeringFiles = []string{"AGENTS.md"}
	} else {
		c.SteeringFiles = slices.Clone(c.SteeringFiles)
	}
	if len(c.ProtectedPaths) == 0 {
		c.ProtectedPaths = []string{".git/**", ".github/**", "sluice.toml"}
	} else {
		c.ProtectedPaths = slices.Clone(c.ProtectedPaths)
		if !slices.Contains(c.ProtectedPaths, ".git/**") {
			c.ProtectedPaths = append(c.ProtectedPaths, ".git/**")
		}
	}
	if c.MaxAttempts == 0 {
		c.MaxAttempts = 2
	}
	if c.MaxNeedsHuman == 0 {
		c.MaxNeedsHuman = 2
	}
	if c.TurnTimeoutSec == 0 {
		c.TurnTimeoutSec = 600
	}
	return c
}

func (c Config) Validate() error {
	if err := c.Writer.Validate("writer"); err != nil {
		return err
	}
	if err := c.Reviewer.Validate("reviewer"); err != nil {
		return err
	}
	if !c.AllowSameVendor && strings.EqualFold(c.Writer.Vendor, c.Reviewer.Vendor) {
		return fmt.Errorf("%w: %w", ErrInvalidConfig, ErrSameVendor)
	}

	if len(c.Verify) <= 0 {
		return fmt.Errorf("verify must not be empty: %w", ErrInvalidConfig)
	}
	for _, cmd := range c.Verify {
		if len(cmd) == 0 || strings.TrimSpace(cmd[0]) == "" {
			return fmt.Errorf("verify command must not be empty: %w", ErrInvalidConfig)
		}
	}

	if c.MaxAttempts < 1 || c.MaxNeedsHuman < 1 || c.TurnTimeoutSec < 1 {
		return ErrInvalidConfig
	}

	return nil
}

type Task struct {
	ID           string   `toml:"id"            json:"id"`
	Goal         string   `toml:"goal"          json:"goal"`
	AllowedPaths []string `toml:"allowed_paths" json:"allowed_paths"`
	// AllowRedBase lets the run start although the checks already fail on the
	// unmodified base, as when the task is to fix a failing test. The base's
	// failures are recorded in [Run.Baseline]; without this flag a red base
	// stops the run before any writer turn.
	AllowRedBase bool `toml:"allow_red_base" json:"allow_red_base,omitempty"`
}

// WithDefaults returns a copy of t with omitted optional fields filled in.
// When AllowedPaths is empty it defaults to ["**"]. Required fields (ID and
// Goal) are never defaulted.
func (t Task) WithDefaults() Task {
	if len(t.AllowedPaths) == 0 {
		t.AllowedPaths = []string{"**"}
	}
	return t
}

// Validate reports whether t satisfies all required fields and boundary rules,
// wrapping [ErrInvalidTask] on failure. ID must match [a-z0-9][a-z0-9-_]{0,63}
// because it is used in branch names (sluice/<id>) and run directory paths.
// Goal and AllowedPaths must be non-empty, and every AllowedPaths glob must
// have valid [path.Match] segment syntax.
func (t Task) Validate() error {
	if !isValidTaskID(t.ID) {
		return fmt.Errorf("task id %q: %w", t.ID, ErrInvalidTask)
	}
	if strings.TrimSpace(t.Goal) == "" {
		return fmt.Errorf("task goal must not be empty: %w", ErrInvalidTask)
	}
	if len(t.AllowedPaths) == 0 {
		return fmt.Errorf("task allowed_paths must not be empty: %w", ErrInvalidTask)
	}
	for _, pat := range t.AllowedPaths {
		if err := validateGlobPattern(pat); err != nil {
			return fmt.Errorf("task allowed_paths %q: %w: %w", pat, err, ErrInvalidTask)
		}
	}
	return nil
}

func isValidTaskID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for i := range len(id) {
		b := id[i]
		isAlphaNum := (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
		if i == 0 && !isAlphaNum {
			return false
		}
		if !isAlphaNum && b != '-' && b != '_' {
			return false
		}
	}
	return true
}

func validateGlobPattern(pattern string) error {
	if strings.TrimSpace(pattern) == "" {
		return errors.New("pattern must not be empty")
	}
	for seg := range strings.SplitSeq(pattern, "/") {
		if seg == "**" {
			continue
		}
		if _, err := path.Match(seg, ""); err != nil {
			return err
		}
	}
	return nil
}
