package policy

import "github.com/BurntSushi/toml"

type Policy struct {
	Model             string   `toml:"model"`
	Base              string   `toml:"base"`
	Verify            []string `toml:"verify"`
	MaxFloorOnlyLines int      `toml:"max_floor_only_lines"`
	MaxFloorOnlyFiles int      `toml:"max_floor_only_files"`
	AlwaysReview      []string `toml:"always_review"`
	PacketBudgetBytes int      `toml:"packeet_budget_bytes"`
}

func LoadPolicy(path string) (Policy, error) {
	var policy Policy
	if _, err := toml.DecodeFile(path, &policy); err != nil {
		return Policy{}, err
	}
	return policy, nil
}
