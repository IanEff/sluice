package mask

type FileMask struct {
	Allow []string `json:"allow"` // nil/empty => strictly read-only (zero writes allowed)
	Deny  []string `json:"deny"`  // Deny always wins over Allow
}

func (m FileMask) Allows(relPath string) bool

// Day-1 presets:
func WriterMask(allowed, protected []string) FileMask // Allow: allowed, Deny: protected
func ReviewerMask() FileMask                          // Allow: nil (read-only across whole repo)

// Shelf presets (20 lines later when you want test-first runs):
// TestOnlyMask(protected) -> Allow: ["**/*_test.go", "**/testdata/**"], Deny: protected
// ImplOnlyMask(allowed, protected) -> Allow: allowed, Deny: append(protected, "**/*_test.go")