package policy

import (
	"errors"
	"fmt"
	"strings"

	"github.com/BurntSushi/toml"
)

var (
	ErrInvalidPolicy = errors.New("invalid policy")
	ErrDirtyWorkTree = errors.New("dirty work tree")
)

type Policy struct {
	Model               string   `toml:"model" json:"model"`
	Base                string   `toml:"base" json:"base"`
	Verify              []string `toml:"verify" json:"verify"`
	MaxFloorOnlyLines   int      `toml:"max_floor_only_lines" json:"max_floor_only_lines"`
	MaxFloorOnlyFiles   int      `toml:"max_floor_only_files" json:"max_floor_only_files"`
	AlwaysReview        []string `toml:"always_review" json:"always_review,omitempty"`
	PacketBudgetBytes   int      `toml:"packet_budget_bytes" json:"packet_budget_bytes"`
	FloorTimeoutSeconds int      `toml:"floor_timeout_seconds" json:"floor_timeout_seconds"`
}

func LoadPolicy(path string) (Policy, error) {
	var policy Policy
	metadata, err := toml.DecodeFile(path, &policy)
	if err != nil {
		return Policy{}, err
	}
	if len(metadata.Undecoded()) > 0 {
		return Policy{}, fmt.Errorf("%w: there's still crap in there", ErrInvalidPolicy)
	}
	policy = policy.WithDefaults()
	if err := policy.Validate(); err != nil {
		return Policy{}, err
	}
	return policy, nil
}

func (p *Policy) WithDefaults() Policy {
	if p.Base == "" {
		p.Base = "main"
	}
	if p.MaxFloorOnlyLines == 0 {
		p.MaxFloorOnlyLines = 80
	}
	if p.MaxFloorOnlyFiles == 0 {
		p.MaxFloorOnlyFiles = 3
	}
	if p.PacketBudgetBytes == 0 {
		p.PacketBudgetBytes = 65536
	}
	if p.FloorTimeoutSeconds == 0 {
		p.FloorTimeoutSeconds = 300
	}
	return p
}

func (p *Policy) Validate() error {
	if p.Model == "" {
		return fmt.Errorf("%w: no model specified", ErrInvalidPolicy)
	}
	if strings.HasSuffix(strings.ToLower(strings.TrimSpace(p.Model)), "-latest") {
		return fmt.Errorf("%w: must select explicity model number", ErrInvalidPolicy)
	}
	if p.MaxFloorOnlyFiles < 0 || p.MaxFloorOnlyLines < 0 {
		return fmt.Errorf("%w: floor must be positive value", ErrInvalidPolicy)
	}
	if p.PacketBudgetBytes < 1024 {
		return fmt.Errorf("%w: packet budget too low", ErrInvalidPolicy)
	}
	if p.FloorTimeoutSeconds <= 0 {
		return fmt.Errorf("floor timeout must be positive: %w", ErrInvalidPolicy)
	}
	return nil
}

func ResolvePath(repoRoot, gitCommonDir, override string) (string, error) {
	//
}
