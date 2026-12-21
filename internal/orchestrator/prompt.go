package orchestrator

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"
)

type SteeringDoc struct {
	Path    string
	Content string
}

// LoadSteeringDocs reads each path in paths from root. Missing files are
// recorded in missing rather than failing, so optional negative-memory files degrade honestly into Run.NotChecked.
func LoadSteeringDocs(root fs.FS, paths []string) (docs []SteeringDoc, missing []string, err error) {
	if root == nil {
		return nil, nil, errors.New("root fs must not be nil")
	}
	for _, path := range paths {
		if !fs.ValidPath(path) {
			return nil, nil, fmt.Errorf("steering path %q: %w", path, fs.ErrInvalid)
		}
		doc, err := fs.ReadFile(root, path)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				missing = append(missing, path)
				continue
			}
			return nil, nil, err
		}
		docs = append(docs, SteeringDoc{Path: path, Content: string(doc)})
	}
	return docs, missing, nil
}

func BuildWriterPrompt(task Task, mask FileMask, docs []SteeringDoc, attempt int, prev *AttemptRecord) string {
	var b strings.Builder

	fmt.Fprintf(&b, "# Task: %s (attempt %d)\n\n", task.ID, attempt)
	fmt.Fprintf(&b, "%s\n\n", strings.TrimSpace(task.Goal))

	b.WriteString("## Boundaries\n")
	b.WriteString("- Do not commit, push, reset, or switch branches. sluice owns git.\n")
	fmt.Fprintf(&b, "- Allowed paths: %s\n", strings.Join(mask.Allow, ", "))
	if len(mask.Deny) > 0 {
		fmt.Fprintf(&b, "- Denied paths: %s\n", strings.Join(mask.Deny, ", "))
	}

	for _, doc := range docs {
		fmt.Fprintf(&b, "\n## Steering: %s\n\n%s\n", doc.Path, strings.TrimSpace(doc.Content))
	}

	if attempt > 1 && prev != nil {
		fmt.Fprintf(&b, "\n=== REPAIR REQUIRED (ATTEMPT %d) ===\n", attempt)
		if prev.WriterTimedOut {
			b.WriteString("The previous attempt ran out of time and its edits were discarded. Make a smaller change.\n")
		}
		if prev.Verify != nil && !prev.Verify.Green {
			fmt.Fprintf(&b, "Verify failed:\n\n%s\n", strings.TrimSpace(prev.Verify.OutputTail))
		}
		if prev.Review != nil && len(prev.Review.Kept) > 0 {
			b.WriteString("Reviewer findings:\n")
			for _, f := range prev.Review.Kept {
				if !f.Blocking {
					continue
				}
				fmt.Fprintf(&b, "- %s:%d %s (quote: %q)\n",
					f.Path, f.Line, f.Claim, f.Quote)
			}
		}
	}

	return b.String()
}

func BuildReviewerPrompt(task Task, baseSHA, headSHA string, docs []SteeringDoc) string {
	var b strings.Builder

	fmt.Fprintf(&b, "# Review Task: %s\n\n", task.ID)
	fmt.Fprintf(&b, "%s\n\n", strings.TrimSpace(task.Goal))

	b.WriteString("## Scope & Rules\n")
	fmt.Fprintf(&b, "- Inspect git diff %s..%s and read full files, callers, callees, and interfaces across the worktree.\n", baseSHA, headSHA)
	b.WriteString("- Strictly read-only: do not create, edit, or delete any file.\n")
	b.WriteString("- Anchor every finding to an exact repo-relative path, 1-based line number, and verbatim quote from the worktree.\n")

	for _, doc := range docs {
		fmt.Fprintf(&b, "\n## Steering: %s\n\n%s\n", doc.Path, strings.TrimSpace(doc.Content))
	}

	b.WriteString("\n## Output Format\n")
	b.WriteString("Respond with a single JSON object and no other text:\n")
	b.WriteString(`{"verdict":"approve|revise","access":"sufficient|insufficient","findings":[{"path":"...","line":1,"quote":"...","claim":"...","blocking":true}],"not_checked":["..."]}` + "\n")
	b.WriteString(`Set "access" to "insufficient" if you could not read all of the diff or a caller you needed to judge it, whatever your verdict; otherwise "sufficient".` + "\n")

	return b.String()
}
