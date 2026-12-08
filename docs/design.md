# sluice v0: technical specification

This document is the concrete build specification for `sluice` v0: exact CLI flags, package boundaries, Go struct definitions, algorithms, wire formats, and conformance tests. Historical background and citations live in [prior-art.md](prior-art.md); step-by-step coding slices live in [build-guide.md](build-guide.md).

## Contents

1. [CLI contract](#1-cli-contract)
2. [Package layout and dependency rules](#2-package-layout-and-dependency-rules)
3. [Data types and interfaces (`internal/gate`)](#3-data-types-and-interfaces-internalgate)
4. [Stage specifications and algorithms](#4-stage-specifications-and-algorithms)
5. [Architecture conformance tests (`I-1`–`I-5`)](#5-architecture-conformance-tests-i-1i-5)

---

## 1. CLI contract

Binary entrypoint: `cmd/sluice/main.go` (builds binary `sluice`).

### Subcommands

```text
sluice check -task "<one-line task summary>" [-policy <path>] [-repo <dir>] [-no-cache]
sluice replay -manifest <path> [-policy <path>] [-repo <dir>]
```

- Invoking `sluice` with no subcommand, an unknown subcommand, or invalid flags prints usage to `stderr` and exits `2`.

### `sluice check` flags (`flag.NewFlagSet("check", flag.ContinueOnError)`)

| Flag | Type | Default | Behavior |
|---|---|---|---|
| `-task` | `string` | `""` | **Required.** Trimmed with `strings.TrimSpace`. If empty, write error to `stderr` and exit `2`. |
| `-policy` | `string` | `""` | Explicit path to `sluice.toml`. When empty, resolve `<repoRoot>/sluice.toml`, falling back to `<gitCommonDir>/sluice/sluice.toml`. |
| `-repo` | `string` | `"."` | Target git working tree directory. Resolved to repo root via `git -C <dir> rev-parse --show-toplevel`. |
| `-no-cache` | `bool` | `false` | When `false`, a hit at `<gitCommonDir>/sluice/records/<DiffHash>.json` skips execution, renders the cached `Record`, and exits `0` or `1`. When `true`, forces a fresh run and overwrites the cache file. |

### Exit codes

- **`0`** — `Record.Verdict.Pass == true`.
- **`1`** — `Record.Verdict.Pass == false` (verify command exited non-zero, or `>= 1` kept `Finding` has `Blocking == true`).
- **`2`** — Harness refusal: bad CLI flags, not a git repo, dirty working tree, missing/unparseable/invalid `sluice.toml`, verify binary missing (`exec.ErrNotFound`) or context cancelled before completion, `GEMINI_API_KEY` empty when `Band == BandReview`, or Gemini API transport/decode error.

---

## 2. Package layout and dependency rules

```text
sluice/
├── cmd/sluice/main.go               # CLI parsing, wiring, cache read/write, exit codes
├── internal/
│   ├── gate/                        # Pure stdlib domain types, pure functions, Check(), FakeReviewer
│   │   ├── policy.go                # Policy struct, WithDefaults(), Validate()
│   │   ├── change.go                # Change, ChangedFile, FileStatus
│   │   ├── shape.go                 # Band, Shape(), matchGlob()
│   │   ├── packet.go                # Packet, FileExcerpt, OmittedFile, BuildPacket(), NumberUnifiedDiff()
│   │   ├── evidence.go              # Finding, DropReason, DroppedFinding, FilterEvidence()
│   │   ├── decide.go                # FloorResult, Verdict, Decide()
│   │   ├── record.go                # Flag, TokenUsage, Record, RenderReport()
│   │   ├── gate.go                  # FloorRunner/Tripwire/Reviewer interfaces, CheckInput, Check()
│   │   └── fake.go                  # FakeReviewer for tests
│   ├── policy/
│   │   └── policy.go                # ResolvePath(), LoadFile() using github.com/BurntSushi/toml -> gate.Policy
│   ├── execfloor/
│   │   └── floor.go                 # Runner implementing gate.FloorRunner via os/exec
│   ├── gitrepo/
│   │   ├── git.go                   # RepoRoot(), CommonDir(), LoadChange() calling git CLI
│   │   └── parse.go                 # SplitLines(), ParseNameStatus(), IsGenerated(), CountDiffLines()
│   ├── gemini/
│   │   └── reviewer.go              # Reviewer implementing gate.Reviewer via google.golang.org/genai
│   ├── tripwire/
│   │   └── loosened.go              # LoosenedTest implementing gate.Tripwire via go/parser + go/ast
│   ├── replay/
│   │   └── replay.go                # Manifest, KeyedChange, AnswerKey, Score, Run()
│   └── architecture/
│       └── architecture_test.go     # Conformance tests for I-1 through I-5
```

**Why `gate.Policy` is declared in `internal/gate` while `toml.DecodeFile` lives in `internal/policy`:**
Struct tags (`toml:"model"`) are plain string literals in Go and require no third-party import. Keeping the `Policy` struct and `Validate()` in `internal/gate` lets `Shape`, `BuildPacket`, and `Record` take `gate.Policy` directly while `internal/gate` remains 100% stdlib-only (`I-1`), and `internal/policy` simply decodes TOML files into `gate.Policy`.

---

## 3. Data types and interfaces (`internal/gate`)

All types below belong to `package gate`. Every field has its final name and serialization tag so files can be implemented incrementally without breaking callers.

### 3.1 Sentinels and `Policy` (`internal/gate/policy.go`)

```go
var (
	ErrInvalidPolicy = errors.New("invalid policy")
	ErrDirtyWorktree = errors.New("working tree has uncommitted changes")
)

type Policy struct {
	Model               string   `toml:"model"                  json:"model"`
	Base                string   `toml:"base"                   json:"base"`
	Verify              []string `toml:"verify"                 json:"verify"`
	MaxFloorOnlyLines   int      `toml:"max_floor_only_lines"   json:"max_floor_only_lines"`
	MaxFloorOnlyFiles   int      `toml:"max_floor_only_files"   json:"max_floor_only_files"`
	AlwaysReview        []string `toml:"always_review"          json:"always_review,omitempty"`
	NeverBranches       []string `toml:"never_branches"         json:"never_branches,omitempty"`
	PacketBudgetBytes   int      `toml:"packet_budget_bytes"    json:"packet_budget_bytes"`
	FloorTimeoutSeconds int      `toml:"floor_timeout_seconds"  json:"floor_timeout_seconds"`
}
```

### 3.2 `Change` (`internal/gate/change.go`)

```go
type FileStatus string

const (
	StatusAdded    FileStatus = "A"
	StatusModified FileStatus = "M"
	StatusDeleted  FileStatus = "D"
)

type ChangedFile struct {
	Path         string     `json:"path"`          // repo-relative, forward-slash separated
	Status       FileStatus `json:"status"`        // "A", "M", or "D"
	Binary       bool       `json:"binary"`        // true when git numstat reports "-\t-"
	Generated    bool       `json:"generated"`     // true for lockfiles / generated code
	AddedLines   int        `json:"added_lines"`   // count of "+" lines in UnifiedDiff
	DeletedLines int        `json:"deleted_lines"` // count of "-" lines in UnifiedDiff
	UnifiedDiff  string     `json:"-"`             // raw `git diff --unified=3` output for this file
	BaseSource   []byte     `json:"-"`             // raw file at BaseSHA (nil if StatusAdded or Binary)
	HeadLines    []string   `json:"-"`             // 0-indexed slice where HeadLines[i] is 1-based line i+1 at HeadSHA (nil if StatusDeleted or Binary)
}

type Change struct {
	RepoRoot string        `json:"repo_root"`
	Branch   string        `json:"branch"`
	BaseSHA  string        `json:"base_sha"`
	HeadSHA  string        `json:"head_sha"`
	Task     string        `json:"task"`
	DiffHash string        `json:"diff_hash"`
	Files    []ChangedFile `json:"files"`
}
```

### 3.3 `Band` (`internal/gate/shape.go`)

```go
type Band string

const (
	BandSkipped   Band = "skipped"
	BandFloorOnly Band = "floor_only"
	BandReview    Band = "review"
)
```

### 3.4 `FloorResult` and `Verdict` (`internal/gate/decide.go`)

```go
type FloorResult struct {
	Cmd        []string `json:"cmd"`
	Green      bool     `json:"green"`
	ExitCode   int      `json:"exit_code"`
	DurationMS int64    `json:"duration_ms"`
	OutputTail string   `json:"output_tail,omitempty"`
}

type Verdict struct {
	Pass   bool   `json:"pass"`
	Reason string `json:"reason,omitempty"` // "" when Pass == true; "floor red" or "blocking finding" when false
}
```

### 3.5 `Finding` and `DroppedFinding` (`internal/gate/evidence.go`)

```go
type Finding struct {
	Path     string `json:"path"`
	Line     int    `json:"line"` // 1-based line number in HEAD
	Quote    string `json:"quote"`
	Claim    string `json:"claim"`
	Blocking bool   `json:"blocking"`
}

type DropReason string

const (
	DropMissingFile   DropReason = "missing_file"
	DropLineOOB       DropReason = "line_oob"
	DropQuoteMismatch DropReason = "quote_mismatch"
)

type DroppedFinding struct {
	Finding Finding    `json:"finding"`
	Reason  DropReason `json:"reason"`
}
```

### 3.6 `Flag`, `Packet`, `TokenUsage`, and `Record` (`packet.go`, `record.go`)

```go
type Flag struct {
	Tripwire      string `json:"tripwire"`
	Path          string `json:"path"`
	Line          int    `json:"line,omitempty"`
	Summary       string `json:"summary"`
	ParentExcerpt string `json:"parent_excerpt,omitempty"`
	HeadExcerpt   string `json:"head_excerpt,omitempty"`
}

type FileExcerpt struct {
	Path         string     `json:"path"`
	Status       FileStatus `json:"status"`
	NumberedDiff string     `json:"numbered_diff"`
}

type OmittedFile struct {
	Path   string `json:"path"`
	Reason string `json:"reason"` // "generated", "binary", or "over_budget"
}

type Packet struct {
	Task         string        `json:"task"`
	FloorSummary string        `json:"floor_summary"`
	Flags        []Flag        `json:"flags,omitempty"`
	Excerpts     []FileExcerpt `json:"excerpts"`
	Omitted      []OmittedFile `json:"omitted,omitempty"`
	Rendered     string        `json:"-"` // exact prompt string sent to Reviewer, <= Policy.PacketBudgetBytes
}

type TokenUsage struct {
	InputTokens   int `json:"input_tokens"`
	OutputTokens  int `json:"output_tokens"`
	ThoughtTokens int `json:"thought_tokens"`
	TotalTokens   int `json:"total_tokens"`
}

type Record struct {
	SchemaVersion int              `json:"schema_version"` // 1
	Timestamp     time.Time        `json:"timestamp"`
	Model         string           `json:"model"`
	Policy        Policy           `json:"policy"`
	Branch        string           `json:"branch"`
	BaseSHA       string           `json:"base_sha"`
	HeadSHA       string           `json:"head_sha"`
	DiffHash      string           `json:"diff_hash"`
	Task          string           `json:"task"`
	Band          Band             `json:"band"`
	Floor         FloorResult      `json:"floor"`
	Flags         []Flag           `json:"flags,omitempty"`
	Kept          []Finding        `json:"kept,omitempty"`
	Dropped       []DroppedFinding `json:"dropped,omitempty"`
	Usage         TokenUsage       `json:"usage"`
	NotChecked    []string         `json:"not_checked"`
	Verdict       Verdict          `json:"verdict"`
}
```

### 3.7 Consumer interfaces and orchestrator (`internal/gate/gate.go`)

```go
type FloorRunner interface {
	RunFloor(ctx context.Context, repoRoot string, cmd []string, timeout time.Duration) (FloorResult, error)
}

type Tripwire interface {
	Name() string
	BlindSpot() string
	Check(c Change) []Flag
}

type Reviewer interface {
	Review(ctx context.Context, model string, pkt Packet) ([]Finding, TokenUsage, error)
}

type CheckInput struct {
	Change    Change
	Policy    Policy
	Floor     FloorRunner
	Tripwires []Tripwire
	Reviewer  Reviewer // may be nil only when Band != BandReview; nil on BandReview returns an error
	Now       func() time.Time
}

func Check(ctx context.Context, in CheckInput) (Record, error)
```

---

## 4. Stage specifications and algorithms

### 4.1 Policy defaults and validation

1. **`Policy.WithDefaults() Policy`** fills zero values before validation:
   - `Base == ""` → `"main"`
   - `MaxFloorOnlyLines == 0` → `80`
   - `MaxFloorOnlyFiles == 0` → `3`
   - `PacketBudgetBytes == 0` → `65536`
   - `FloorTimeoutSeconds == 0` → `300`
2. **`Policy.Validate() error`** wraps `ErrInvalidPolicy` if any of these hold:
   - `strings.TrimSpace(p.Model) == ""`
   - `strings.HasSuffix(strings.ToLower(strings.TrimSpace(p.Model)), "-latest")`
   - `len(p.Verify) == 0 || strings.TrimSpace(p.Verify[0]) == ""`
   - `p.MaxFloorOnlyLines < 0 || p.MaxFloorOnlyFiles < 0`
   - `p.PacketBudgetBytes < 1024`
   - `p.FloorTimeoutSeconds <= 0`
3. **`policy.ResolvePath(repoRoot, gitCommonDir, override string) (string, error)`**:
   - If `override != ""`: check `os.Stat(override)`; return it or error.
   - Check `<repoRoot>/sluice.toml`; if it exists, return it.
   - Check `<gitCommonDir>/sluice/sluice.toml`; if it exists, return it.
   - Otherwise return a descriptive "no sluice.toml found" error (mapped to exit `2`).

### 4.2 `DiffHash` and record cache

Compute `DiffHash` deterministically using `crypto/sha256` and `encoding/json` over an unexported struct:

```go
type hashInput struct {
	SchemaVersion int    `json:"v"` // 1
	Policy        Policy `json:"policy"`
	BaseSHA       string `json:"base_sha"`
	HeadSHA       string `json:"head_sha"`
	Task          string `json:"task"`
}
```

`DiffHash` is the first 16 lowercase hex characters (`hex.EncodeToString(sum[:8])`, 64 bits) or full 64-char SHA-256 hex (use full 64-char hex in filenames to avoid truncation ambiguity: `<gitCommonDir>/sluice/records/<DiffHash>.json`).

Write cache files atomically: `os.MkdirAll(<gitCommonDir>/sluice/records, 0o755)`, write JSON to `<path>.tmp`, then `os.Rename(<path>.tmp, <path>)`.

### 4.3 Git snapshot (`internal/gitrepo`)

Run every git command as `exec.CommandContext(ctx, "git", "-C", dir, ...)` with `LC_ALL=C` in `cmd.Env` so git output never localizes.

1. **Repo paths:**
   - `RepoRoot`: `git -C <dir> rev-parse --show-toplevel` (trim trailing newline).
   - `CommonDir`: `git -C <repoRoot> rev-parse --path-format=absolute --git-common-dir` (trim trailing newline).
2. **Clean-tree guard:**
   - `git -C <repoRoot> status --porcelain`
   - If `strings.TrimSpace(out) != ""`, return `fmt.Errorf("%w:\n%s", gate.ErrDirtyWorktree, out)` → exit `2`.
3. **Commits & branch:**
   - `Branch`: `git -C <repoRoot> rev-parse --abbrev-ref HEAD`
   - `HeadSHA`: `git -C <repoRoot> rev-parse HEAD`
   - `BaseSHA`: `git -C <repoRoot> merge-base <policy.Base> HEAD`
4. **Changed file list:**
   - `git -C <repoRoot> diff --name-status --no-renames <BaseSHA>..<HeadSHA>`
   - Each non-empty line splits on `\t` into `(status, path)` where `status` is `"A"`, `"M"`, or `"D"`. Sort `Files` by `Path` ascending for determinism.
   - Binary detection: run `git -C <repoRoot> diff --numstat --no-renames <BaseSHA>..<HeadSHA>`. Any line starting with `"-\t-\t"` marks that path `Binary = true`.
5. **Per-file content & diff (for each non-binary `ChangedFile`):**
   - `UnifiedDiff`: `git -C <repoRoot> diff --unified=3 --no-renames <BaseSHA>..<HeadSHA> -- <Path>`
   - Count `AddedLines` (lines in `UnifiedDiff` after the first `@@ ` starting with `'+'`) and `DeletedLines` (lines after the first `@@ ` starting with `'-'`).
   - If `Status == StatusModified || Status == StatusDeleted`: `BaseSource` = bytes from `git -C <repoRoot> show <BaseSHA>:<Path>`.
   - If `Status == StatusAdded || Status == StatusModified`: `headBytes` = bytes from `git -C <repoRoot> show <HeadSHA>:<Path>`, split into `HeadLines` via `SplitLines(headBytes)`.
6. **`SplitLines(b []byte) []string`** *(watch Go's `strings.Split` trap!)*:
   - If `len(b) == 0`, return `nil` (do **not** call `strings.Split("", "\n")`, which returns `[""]` of length 1).
   - Convert to `string`, replace `"\r\n"` with `"\n"`, strip at most one trailing `"\n"` via `strings.TrimSuffix(s, "\n")`, and return `strings.Split(s, "\n")`.
   - With this rule, 1-based line `L` is always `HeadLines[L-1]`.
7. **`IsGenerated(path string, headLines []string) bool`**:
   - True if `path.Base(p)` is `"go.sum"`, `"package-lock.json"`, `"pnpm-lock.yaml"`, `"yarn.lock"`, `"Cargo.lock"`, or `"uv.lock"`.
   - True if `strings.HasSuffix(p, ".pb.go")`, `strings.HasSuffix(p, "_gen.go")`, or `strings.HasSuffix(p, ".gen.go")`.
   - True if any of the first 5 lines of `headLines` begins with `"// Code generated "` and ends with `" DO NOT EDIT."` (standard Go `cmd/go` marker).

### 4.4 `Shape` and glob matching (`internal/gate/shape.go`)

`matchGlob(pattern, relPath string) bool` (stdlib `path` + `strings`, no external library):
1. Clean both strings with `path.Clean`.
2. If `strings.HasSuffix(pattern, "/**")`: let `prefix = strings.TrimSuffix(pattern, "/**")`. Return `relPath == prefix || strings.HasPrefix(relPath, prefix+"/")`. (This handles `"cmd/**"` matching `"cmd/sluice/main.go"`, which stdlib `path.Match` alone does not.)
3. If `!strings.Contains(pattern, "/")`: `ok, _ := path.Match(pattern, path.Base(relPath)); return ok`.
4. Otherwise: `ok, _ := path.Match(pattern, relPath); return ok`.

`Shape(c Change, p Policy) Band`:
1. If `c.Branch` matches any pattern in `p.NeverBranches`: return `BandSkipped`.
2. Initialize `files = 0`, `lines = 0`, `forced = false`.
3. Loop over `f` in `c.Files`:
   - If `f.Generated`: continue (ignored for sizing and `AlwaysReview`).
   - `files++`
   - `lines += f.AddedLines + f.DeletedLines`
   - If `f.Path` matches any pattern in `p.AlwaysReview`: `forced = true`.
4. If `forced`: return `BandReview`.
5. If `lines < p.MaxFloorOnlyLines && files < p.MaxFloorOnlyFiles`: return `BandFloorOnly`.
6. Return `BandReview`.

### 4.5 Running the floor (`internal/execfloor`)

`RunFloor(ctx context.Context, repoRoot string, argv []string, timeout time.Duration) (gate.FloorResult, error)`:
1. Create timeout context: `runCtx, cancel := context.WithTimeout(ctx, timeout); defer cancel()`.
2. Build command: `cmd := exec.CommandContext(runCtx, argv[0], argv[1:]...)`, `cmd.Dir = repoRoot`.
3. Put child in its own Unix process group so timeouts kill grandchild test binaries too:
   ```go
   cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
   cmd.Cancel = func() error {
       return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
   }
   cmd.WaitDelay = 2 * time.Second
   ```
4. Attach both `cmd.Stdout` and `cmd.Stderr` to one thread-safe tail ring buffer capped at `16384` bytes (`16 KB`).
5. Time `err := cmd.Run()`.
6. Result classification:
   - `err == nil`: return `FloorResult{Cmd: argv, Green: true, ExitCode: 0, DurationMS: ms, OutputTail: tail.String()}, nil`.
   - `runCtx.Err() != nil` (timed out or user pressed Ctrl-C): if `errors.Is(runCtx.Err(), context.DeadlineExceeded)`, return `FloorResult{Cmd: argv, Green: false, ExitCode: -1, DurationMS: ms, OutputTail: tail.String() + "\n[sluice: floor timed out]"}, nil` (a timed-out test suite is a red floor → exit `1`). If parent `ctx` was cancelled by Ctrl-C, return `FloorResult{}, ctx.Err()` (exit `2`).
   - `if exitErr, ok := errors.AsType[*exec.ExitError](err); ok`: return `FloorResult{Cmd: argv, Green: false, ExitCode: exitErr.ExitCode(), DurationMS: ms, OutputTail: tail.String()}, nil` (exit `1`).
   - Any other error (e.g. binary not found on `PATH`): return `FloorResult{}, err` (exit `2`).

### 4.6 `BuildPacket` and `NumberUnifiedDiff` (`internal/gate/packet.go`)

#### `NumberUnifiedDiff(rawDiff string) string`

Converts one file's `git diff --unified=3` output into line-numbered HEAD excerpts:
1. Split `rawDiff` on `"\n"`. Ignore all lines before the first line starting with `"@@ "`.
2. When a line starts with `"@@ "`:
   - Extract the `+newStart` integer from `@@ -old[,count] +newStart[,count] @@` (find `" +"`, read digits until `','` or `' '`, parse with `strconv.Atoi`).
   - Set `headLine = newStart`.
   - Append the `"@@ ..."` line unchanged.
3. For subsequent lines until the next `"@@ "`:
   - Prefix `' '` (context): emit `fmt.Sprintf("L%04d |  %s", headLine, line[1:])`, then `headLine++`.
   - Prefix `'+'` (added): emit `fmt.Sprintf("L%04d | +%s", headLine, line[1:])`, then `headLine++`.
   - Prefix `'-'` (deleted): emit `fmt.Sprintf("    - | -%s", line[1:])` (`headLine` does **not** change).
   - Prefix `'\\'` (`\ No newline at end of file`): skip.

#### Priority packing and byte budget (`p.PacketBudgetBytes`)

1. Immediately place any file with `f.Generated == true` into `Omitted` (`Reason: "generated"`) and any file with `f.Binary == true` into `Omitted` (`Reason: "binary"`).
2. Sort remaining candidate files into 4 priority buckets (preserving alphabetical `Path` order within each bucket):
   - Bucket 0: path matches `p.AlwaysReview`
   - Bucket 1: non-test files (`!strings.HasSuffix(path, "_test.go")`)
   - Bucket 2: `*_test.go` files referenced by at least one `Flag`
   - Bucket 3: all other `*_test.go` files
3. Render the fixed header first:
   ```text
   TASK: <c.Task>
   FLOOR: PASS (<floor.DurationMS>ms) — <strings.Join(floor.Cmd, " ")>
   FLAGS (<len(flags)>):
   - [<flag.Tripwire>] <flag.Path>:<flag.Line> — <flag.Summary>
     Parent:
       <flag.ParentExcerpt>
     Head:
       <flag.HeadExcerpt>

   DIFF EXCERPTS (cite exact path, integer line from L0000 column, and exact code text after "| +" or "|  "):
   ```
4. For each candidate file in priority order, format its section:
   ```text
   === <f.Path> (<f.Status>) ===
   <NumberUnifiedDiff(f.UnifiedDiff)>
   ```
   If `len(renderedSoFar) + len(section) <= p.PacketBudgetBytes`, append `section` and add `FileExcerpt` to `Packet.Excerpts`. Otherwise do **not** append it; add `OmittedFile{Path: f.Path, Reason: "over_budget"}` to `Packet.Omitted` and continue checking smaller subsequent files (or stop — continuing lets a small high-signal file fit if one huge file overflowed).

### 4.7 `FilterEvidence` (`internal/gate/evidence.go`)

Index `c.Files` by `Path` into a map (excluding `StatusDeleted` and `Binary` files, which have no `HeadLines`). For each `f` in `raw`:
1. Look up `file, ok := filesByPath[f.Path]`. If `!ok || len(file.HeadLines) == 0`: append `DroppedFinding{Finding: f, Reason: DropMissingFile}`; continue.
2. If `f.Line < 1 || f.Line > len(file.HeadLines)`: append `DroppedFinding{Finding: f, Reason: DropLineOOB}`; continue.
3. Match `f.Quote`:
   - Normalize `quote := strings.TrimSpace(f.Quote)`. If `quote == ""`, drop with `DropQuoteMismatch`.
   - Split `quoteLines := SplitLines([]byte(quote))`.
   - Check `f.Line + len(quoteLines) - 1 <= len(file.HeadLines)`. If out of bounds, drop with `DropQuoteMismatch`.
   - For **`len(quoteLines) == 1`**: match succeeds if `strings.Contains(strings.TrimSpace(file.HeadLines[f.Line-1]), quote)` (so quoting either the whole line or the expression on that line resolves cleanly) AND `len(quote) >= 3` (unless the trimmed head line itself is `< 3` chars and equals `quote` exactly, e.g. `"}"`).
   - For **`len(quoteLines) > 1`**: match succeeds if for every `i` in `0..len(quoteLines)-1`, `strings.TrimSpace(file.HeadLines[f.Line-1+i]) == strings.TrimSpace(quoteLines[i])`.
   - If matched, append `f` to `kept`; else append `DroppedFinding{Finding: f, Reason: DropQuoteMismatch}`.

### 4.8 `Decide`, `Record.NotChecked`, and `RenderReport`

1. **`Decide(floor FloorResult, kept []Finding) Verdict`**:
   - If `!floor.Green`: return `Verdict{Pass: false, Reason: "floor red"}`.
   - If any `f` in `kept` has `f.Blocking`: return `Verdict{Pass: false, Reason: "blocking finding"}`.
   - Return `Verdict{Pass: true}`.
2. **`Record.NotChecked` population rules (in `gate.Check`)**:
   - Initialize `notChecked := []string{}` (non-nil empty slice so JSON encodes `[]`, never `null`).
   - `Band == BandSkipped`: append `"all checks (never_branches)"`.
   - `Band == BandFloorOnly` (and floor green): append `"reviewer (band=floor_only)"`.
   - `!Floor.Green`: append `"reviewer (floor_red)"`.
   - `Band == BandReview` and floor green:
     - For each `om` in `pkt.Omitted`: append `fmt.Sprintf("omitted (%s): %s", om.Reason, om.Path)`.
     - For each `tw` in `in.Tripwires`: append `fmt.Sprintf("tripwire blind spot (%s): %s", tw.Name(), tw.BlindSpot())`.
3. **`RenderReport(w io.Writer, r Record) error`**:
   - Reads **only** `r` (`Record`) and formats human-readable lines to `w` matching the format in [overview.md](overview.md):
     - Header line: `PASS` (when `r.Verdict.Pass`) or `VETO` (when `!r.Verdict.Pass`), followed by `sluice check (band: <r.Band>, base: <shortBase>, head: <shortHead>)`.
     - If `!r.Verdict.Pass`: `Reason: <r.Verdict.Reason>`.
     - Floor line: `Floor:  PASS|FAIL (<duration>) — <cmd>`; if `!r.Floor.Green` and `r.Floor.OutputTail != ""`, print `r.Floor.OutputTail` indented below it.
     - Flags (if `len(r.Flags) > 0`).
     - Blocking findings (`f.Blocking == true`), then non-blocking notes (`f.Blocking == false`), each showing `<Path>:<Line>`, quoted line, and `<Claim>`.
     - Summary line on `BandReview`: note count, dropped count by reason, and token counts.
     - Always print `Not checked:` (`none` if `len(r.NotChecked) == 0`, otherwise one `  - <item>` line per entry).

### 4.9 `internal/gemini` contract (`google.golang.org/genai`)

- Constructor: `NewReviewer(ctx context.Context, apiKey string) (*Reviewer, error)` calling:
  ```go
  client, err := genai.NewClient(ctx, &genai.ClientConfig{
      APIKey:  apiKey,
      Backend: genai.BackendGeminiAPI,
  })
  ```
- System instruction:
  ```text
  You are a code-review gate examining a bounded git diff packet. You have no repo exploration tools.
  Report only concrete behavioral bugs, broken invariants, missing wiring, security holes, or tests weakened to mask a bug relative to TASK.
  Ignore style, formatting, naming preferences, and anything a compiler or linter checks.
  Every finding MUST cite an exact file path from the packet, its integer HEAD line number from the L0000 column (never a deleted "    - |" line), and a verbatim quote from that HEAD line.
  Set blocking=true only for real defects; set blocking=false for non-fatal notes or unverifiable cross-file concerns. If you find no issues, return {"findings": []}.
  ```
- Structured output schema (`GenerateContentConfig`):
  - `Tools: nil`
  - `Temperature: genai.Ptr[float32](0.0)`
  - `ResponseMIMEType: "application/json"`
  - `ResponseSchema`: object with required property `"findings"` (array of objects, each requiring `"path"` string, `"line"` integer, `"quote"` string, `"claim"` string, `"blocking"` boolean).
- Decode `resp.Text()` via `json.Unmarshal` into `struct { Findings []gate.Finding `json:"findings"` }`.
- Map `resp.UsageMetadata` (when non-nil):
  - `InputTokens = int(u.PromptTokenCount)`
  - `OutputTokens = int(u.CandidatesTokenCount)`
  - `ThoughtTokens = int(u.ThoughtsTokenCount)`
  - `TotalTokens = int(u.TotalTokenCount)`

### 4.10 `internal/tripwire` (`LoosenedTest`)

- `Name() string`: `"loosened-test"`
- `BlindSpot() string`: `"inspects changed *_test.go ASTs only; misses assertions loosened inside unchanged cross-file helpers or golden files"`
- `Check(c gate.Change) []gate.Flag`:
  1. Scan `c.Files`: verify at least one changed non-generated file ends with `.go` and **not** `_test.go`. If none, return `nil` (pure test refactorings never fire).
  2. For each changed file where `f.Status == gate.StatusModified` and `strings.HasSuffix(f.Path, "_test.go")` and `len(f.BaseSource) > 0 && len(f.HeadLines) > 0`:
     - Parse `f.BaseSource` and `strings.Join(f.HeadLines, "\n")` with `go/parser.ParseFile(fset, f.Path, src, 0)`. If either fails to parse, skip (the floor's `go test` catches syntax errors).
     - Index top-level `func Test*(t *testing.T)` declarations by function name in both ASTs.
     - For each `Test*` present in both base and head, compare three metrics extracted via `ast.Inspect`:
       1. **Failure-call count:** calls to selector methods `Fatal`, `Fatalf`, `Error`, `Errorf`, `Fail`, `FailNow` (plus `Require*`/`Assert*` if present). Flag if `headFailCalls < baseFailCalls`.
       2. **Subtest / table element count:** composite literals (`*ast.CompositeLit`) assigned to slice or map types inside `Test*` (or `t.Run` call counts). Flag if any matching composite literal's `len(Elts)` decreased (`headCases < baseCases`).
       3. **Deleted `Test*` function:** a `Test*` function existed in `Base` and is absent in `Head` while non-test `.go` changed.
     - For each flagged function, emit a `gate.Flag` with `Line` set to the `Test*` function's 1-based line in `Head` (`1` if deleted), `Summary` naming which metric shrank, and `ParentExcerpt` / `HeadExcerpt` sliced from the function's byte span (capped at 20 lines each).

---

## 5. Architecture conformance tests (`I-1`–`I-5`)

Implemented in `internal/architecture/architecture_test.go` and run on every `go test ./...`:

1. **`TestI1_VendorQuarantine`**: Run `go list -json ./...` and inspect each package's production `Imports` slice (not `TestImports`, so test helpers like `go-cmp` and `txtar` are allowed in `_test.go` files):
   - For `internal/gate`: every import path must contain **no dot (`"."`)** in its first path segment (stdlib only).
   - Across the entire module: `google.golang.org/genai` may appear in `Imports` (or `Deps`) **only** for `internal/gemini` and `cmd/sluice`.
2. **`TestI2_DecidePurity`**: Parse `internal/gate/decide.go` with `go/parser.ParseFile`. Walk all `*ast.Ident` nodes and fail if any identifier is `"Policy"`, `"Reviewer"`, `"Flag"`, `"Tripwire"`, `"TokenUsage"`, or `"Packet"`.
3. **`TestI3_RedFloorShortCircuitsReviewer`** (in `internal/gate/gate_test.go` and verified present by `architecture_test.go`): Run `gate.Check` on a `BandReview` change with a `FloorRunner` returning `Green: false` and `&gate.FakeReviewer{}`; assert `fake.Calls == 0` and `slices.Contains(rec.NotChecked, "reviewer (floor_red)")`.
4. **`TestI4_PolicyRejectsUnpinnedModels`** & **`TestI4_ReportReadsOnlyRecord`**: Assert `Policy.Validate()` rejects `""` and `"gemini-4-neon-latest"`, and parse `internal/gate/record.go` to verify `RenderReport` takes `(io.Writer, Record)` with no other parameters.
5. **`TestI5_TripwireFixturesAndNoLibraryExit`**:
   - Assert every tripwire returned by `tripwire.Default()` has `strings.TrimSpace(tw.BlindSpot()) != ""`, at least one `.txtar` file in `internal/tripwire/testdata/<name>/accepted/` (all producing 0 flags), and at least one `.txtar` file in `internal/tripwire/testdata/<name>/firing/` (all producing `>= 1` flag).
   - Parse every non-`_test.go` file outside `cmd/` with `go/parser` and fail if any call targets `panic`, `os.Exit`, or `log.Fatal*`.
