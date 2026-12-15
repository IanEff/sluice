package workspace

import (
	"context"
	"log/slog"
	"os"
	"strings"

	"github.com/ianeff/sluice/internal/orchestrator"
)

// VerifyFindings checks each reviewer finding against the files in worktreeDir
// inside a traversal-safe [os.Root], partitioning raw into kept findings and
// dropped findings tagged with their [orchestrator.DropReason].
func (g *Git) VerifyFindings(ctx context.Context, worktreeDir string, raw []orchestrator.Finding) (kept []orchestrator.Finding, dropped []orchestrator.DroppedFinding, err error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}

	root, err := os.OpenRoot(worktreeDir)
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			slog.Warn("close worktree root", "dir", worktreeDir, "err", closeErr)
		}
	}()

	for _, f := range raw {
		rel := strings.TrimPrefix(strings.TrimSpace(f.Path), "./")
		data, readErr := root.ReadFile(rel)
		if readErr != nil {
			dropped = append(dropped, orchestrator.DroppedFinding{
				Finding: f,
				Reason:  orchestrator.DropMissingFile,
			})
			continue
		}

		lines := splitLines(data)
		if f.Line < 1 || f.Line > len(lines) {
			dropped = append(dropped, orchestrator.DroppedFinding{
				Finding: f,
				Reason:  orchestrator.DropLineOOB,
			})
			continue
		}

		if !quoteMatches(lines, f.Line, f.Quote) {
			dropped = append(dropped, orchestrator.DroppedFinding{
				Finding: f,
				Reason:  orchestrator.DropQuoteMismatch,
			})
			continue
		}

		kept = append(kept, f)
	}

	return kept, dropped, nil
}

func splitLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	s := strings.ReplaceAll(string(data), "\r\n", "\n")
	s = strings.TrimSuffix(s, "\n")
	return strings.Split(s, "\n")
}

func quoteMatches(lines []string, line int, quote string) bool {
	norm := strings.TrimSpace(strings.ReplaceAll(quote, "\r\n", "\n"))
	if norm == "" {
		return false
	}
	qLines := strings.Split(norm, "\n")
	if len(qLines) == 1 {
		return strings.Contains(lines[line-1], qLines[0])
	}
	if line-1+len(qLines) > len(lines) {
		return false
	}
	for i, ql := range qLines {
		want := strings.TrimSpace(ql)
		got := strings.TrimSpace(lines[line-1+i])
		if want == "" {
			if got != "" {
				return false
			}
			continue
		}
		if !strings.Contains(got, want) {
			return false
		}
	}
	return true
}
