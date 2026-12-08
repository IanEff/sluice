# AGENTS.md

Operating contract, architectural invariants, and Go house rules for `sluice`. Every contributor and coding agent (including harnesses that load `AGENTS.md` alone) works under this file.

`sluice` is a vendor-neutral boundary merge gate (`sluice check`) written in Go. Any human or coding agent can author a diff; `sluice` runs deterministic checks plus a single tool-less review call against `gemini-4-neon` and decides whether the change passes. Read **§1 (Scope & change discipline)** and **§2 (Architecture & invariants)** before editing code or running commands; **§§3–5** govern Go idioms, doc comments, and tests.

---

## 1. Scope & change discipline

- **Ship wired and verified:** Every new type or function lands with tests and live call-site wiring (into `cmd/sluice` or its consuming package), verified by `go test -race ./...` and `go vet ./...`. Unwired seams and dead code are defects.
- **Grow packages on demand:** Create an `internal/*` directory only when adding concrete code to it; never scaffold empty placeholder packages.
- **v0 scope boundary:** v0 implements `sluice check` and `sluice replay` only. Worker dispatch, terminal/tmux orchestration, container sandboxes, task-file schemas, multi-turn reviewer loops, and repo-exploration tools on `Reviewer` are out of scope. Propose scope expansions or new third-party dependencies explicitly and wait for maintainer approval before implementing them.
- **Packet-only reviewer constraint:** `Reviewer` receives a bounded `Packet` and zero tools (`Tools: nil`). If a defect class cannot be caught from `Packet` alone, document the recall gap rather than adding an agent tool loop to `Reviewer`.
- **Read-only answer keys:** Automated runs may execute `sluice replay` and record scores, never edit ground-truth answer keys or re-label expected findings (`real` vs `noise`).
- **Execution safety:** Never spawn nested headless coding agents or bypass sandbox/permission flags from inside this repository without explicit operator approval.

---

## 2. Architecture, invariants, and verification

`sluice` separates scrutiny sizing from readiness gating (*Agentic Reliability Engineering*, ch. 8): `Shape` maps diff size and touched paths to a scrutiny band, while `Decide` evaluates readiness as a strict conjunction where any single failure vetoes. Architectural rules live as `go test` conformance checks in `internal/architecture` (following `kojah/gohawk`), and external processes (`git`, verify commands) split into pure parsers and thin runners (*The Power of Go: Tools*, `bitfield/tpg-tools`, ch. 7).

### CLI exit contract

- **`0`** — gate green (`Record.Verdict.Pass == true`).
- **`1`** — gate veto (`FloorResult.Green == false`, or at least one kept blocking `Finding`).
- **`2`** — harness refusal (dirty working tree, missing or invalid `sluice.toml`, `*-latest` model alias, unset `GEMINI_API_KEY` when `BandReview` is required, or upstream API failure). Never round an infrastructure failure to `0`, and never report it as `1`.

### Package boundaries

| Package | Owns | Refuses |
|---|---|---|
| `cmd/sluice` | CLI flags, signal context, `<git-common-dir>/sluice/` policy fallback and record cache, process exit codes `0`/`1`/`2` | Domain branching, diff parsing, or direct SDK calls |
| `internal/gate` | Pure stdlib domain core: `Policy`, `Change`, `Packet`, `Record`, `Shape`, `BuildPacket`, `FilterEvidence`, `Decide`, `RenderReport`, consumer interfaces (`FloorRunner`, `Tripwire`, `Reviewer`), `FakeReviewer`, `Check` | Any third-party import, `os/exec`, filesystem writes, or network I/O |
| `internal/gitrepo` | Clean-worktree check (`git status --porcelain`), `merge-base..HEAD` diff loading, `BaseSource` and 1-based `HeadLines` indexing into `gate.Change` | Mutating git state or reading a dirty tree unless an explicit worktree mode is requested |
| `internal/execfloor` | Running `Policy.VerifyCmd` in an isolated process group (`Setpgid: true`) with timeout, direct exit-code capture, and a fixed-size output tail buffer | Shell pipes that mask exit codes; calling any model |
| `internal/tripwire` | Deterministic AST checks (starting with `LoosenedTest` via `go/parser` + `go/ast`) that emit `[]gate.Flag` and declare `BlindSpot() string` | Vetoing a change on its own |
| `internal/gemini` | `gate.Reviewer` adapter calling pinned `gemini-4-neon` with `Tools: nil` and a JSON `ResponseSchema` for `[]gate.Finding` | Leaking `google.golang.org/genai` types past its own package boundary |
| `internal/replay` | Running a frozen `Policy` + `[]KeyedChange` through `gate.Check` and scoring `[]Record` against an `AnswerKey` | Being imported by `internal/gate` or `cmd/sluice`'s `check` path |
| `internal/architecture` | `go test` conformance checks enforcing `I-1` through `I-5` over the import graph, ASTs, and `testdata/` fixtures | Production runtime code |

### Numbered invariants (enforced as tests in `internal/architecture`)

1. **I-1 · Vendor quarantine:** Only `internal/gemini` (and `cmd/sluice` transitively) may import `google.golang.org/genai`. `internal/gate` imports the Go standard library alone.
2. **I-2 · Gate purity:** `Decide` in `internal/gate` compiles over `(FloorResult, []Finding)` alone, with zero references to `Reviewer`, `Policy`, `Flag`, or `TokenUsage`. Readiness is a conjunction of minimums — one red floor or one kept blocking finding vetoes the run, and nothing is averaged.
3. **I-3 · Red-floor short-circuit:** When `FloorResult.Green` is `false`, `Check` skips `Tripwire`, `BuildPacket`, and `Reviewer`, makes zero `Reviewer` calls, and appends `"reviewer (floor_red)"` to `Record.NotChecked`.
4. **I-4 · Frozen provenance & single-source output:** `Policy.Validate()` rejects empty model IDs and `*-latest` aliases. `Record` is the sole canonical run struct; `RenderReport` reads `Record` directly so human terminal output and `<git-common-dir>/sluice/records/<DiffHash>.json` cannot disagree. Every skipped stage, budget-omitted path (`PacketBudgetBytes`), and active `Tripwire.BlindSpot()` is recorded in `Record.NotChecked`.
5. **I-5 · Tripwire honesty & library termination:** Every registered `Tripwire` returns a non-empty `BlindSpot()` and passes at least one accepted (zero-flag) `.txtar` fixture and one diagnostic (firing) `.txtar` fixture in `testdata/`. No package outside `cmd/sluice` calls `panic`, `log.Fatal`, or `os.Exit`.

### Verification commands

- **Inner loop (offline, zero tokens, <1s):** `go test -race ./...` and `go vet ./...`
- **Live Gemini adapter smoke test (opt-in):** `GEMINI_API_KEY=... go test -tags=integration ./internal/gemini`

---

## 3. Go house rules

- **Modern Go (1.26+) across everything:** Write current Go stdlib idioms across production and test files. Use `errors.AsType[T]`, `sync.WaitGroup.Go`, `testing/synctest`, `context.WithoutCancel`, `any`, `min`/`max`/`clear`, `log/slog`, and generic `slices`/`maps` helpers. Pre-1.25 patterns (`interface{}`, `wg.Add(1)` goroutine boilerplate, `tc := tc` loop captures) are forbidden.
- **Top-down file order (stepdown rule):** Go has no forward-declaration requirement, so order every `.go` file from headline down to plumbing:
  1. `package` clause and package doc comment
  2. `import` block (stdlib, blank line, third-party)
  3. Package-level `const`, `var`, and sentinel errors (`var ErrDirtyWorktree = errors.New(...)`)
  4. Primary exported type (`type Policy struct { ... }`)
  5. Constructor immediately below its type (`func LoadPolicy(...) (Policy, error)`)
  6. Exported methods grouped by receiver in rough call order
  7. Unexported helpers placed below their first caller (never piled above exported entrypoints)
  In `cmd/sluice/main.go`, `main()` sits at the top and delegates immediately to `run(ctx, args, stdout, stderr) int`, followed by wiring helpers in execution order.
- **Errors:** Wrap with `%w`; check sentinels with `errors.Is`. Extract typed errors with `errors.AsType[T](err)` (for example, `if exitErr, ok := errors.AsType[*exec.ExitError](err); ok`) instead of the two-line `var target T; errors.As` dance. Combine multi-step cleanup or validation errors with `errors.Join`.
- **Return literal `nil` for nil errors:** Never return a typed-nil concrete pointer through an `error` interface.
- **Accept interfaces, return structs:** Define narrow consumer interfaces (`FloorRunner`, `Tripwire`, `Reviewer`) in the package that calls them (`internal/gate`), never beside the adapter that implements them.
- **`context.Context` first, never on a struct:** Pass `ctx context.Context` as the first parameter of every blocking or I/O function. Never store a context in a struct field or call `context.Background()` below `cmd/sluice` and tests.
- **Context decoupling only at lifecycle edges:** Leaf runners and clients obey cancellation on the `ctx` they receive. `context.WithoutCancel` paired with a bounded timeout is reserved for outermost cleanup paths (such as flushing a terminal `Record` on interrupt).
- **Edge and `defer` errors get logged:** At outermost boundaries or inside `defer` cleanups where an error cannot be returned, log it via `slog.Warn` or `slog.Error` — never silence it with `_ =`.
- **Concurrency:** Run every test suite under `-race`. Launch tracked goroutines with `wg.Go(func() { ... })` and test time/concurrency determinism with `testing/synctest` instead of `time.Sleep`.
- **Tooling & modernizers:** Check signatures with `go doc` or `gopls` rather than guessing or blind text-replacing. Run `go fix` only as a reviewed diff, never as an automated pre-commit hook.
- **Justify every `//nolint:gosec`:** Name the rule ID and trust boundary on the same line, e.g. `//nolint:gosec // G304: path resolved under git common dir, never untrusted input`.

---

## 4. Comments and doc comments

Every exported identifier — package, type, func, const, var, and any struct field whose contract isn't self-evident from its name and type — carries a doc comment. Write for two readers who were absent when the code was designed: `pkg.go.dev`, and a maintainer returning cold months later with no context loaded.

### What belongs

1. **Lead with the invariant, not the mechanism.** State what must permanently hold, rather than narrating how the current body happens to loop.
   - Weak: `Packet holds a task string, flags, and file excerpts.`
   - Right: `Packet is the bounded, line-numbered evidence dossier handed to a Reviewer — capped at Policy.PacketBudgetBytes, with omitted paths recorded in Omitted so nothing drops silently.`
2. **State the refusal boundary alongside the job.** Half of a type's contract is what it refuses to do; a reader should be able to spot an architectural violation from `go doc` alone.
3. **Em-dash the reason onto the fact.** One declarative clause, then the engineering reason after an em-dash.
   - Weak: `Verdict represents the readiness state produced when the floor and findings are evaluated together.`
   - Right: `Verdict is a conjunction of minimums, never an average — a red FloorResult or one kept blocking Finding vetoes the entire change.`
4. **Numbers and symbols over qualifiers.** Cite the real constant or field (`MaxFloorOnlyLines = 80`, `PacketBudgetBytes`) instead of words like "small," "conservative," or "bounded."
5. **Struct fields use `meaning — boundary`.** Write `HeadLines []string // 1-based lines at HEAD; indexed once by gitrepo and read by BuildPacket and FilterEvidence` instead of `HeadLines is the slice of head lines`.
6. **Start mechanically with the identifier name.** Begin `// FilterEvidence partitions ...` to satisfy `go doc`, then state the contract immediately without throat-clearing ("FilterEvidence is a helper function that...").

### What stays out

7. **No process or ticket shrapnel.** Omit milestone names, PR or issue numbers, and internal shorthand from source comments; state the rule itself in plain English and leave history to commit messages.
8. **No restating identifiers or teaching Go.** Delete any comment that merely echoes the signature or explains standard Go mechanics (channels, mutexes, `io.Writer`, `context.Context`).
9. **One or two sentences max, zero marketing adjectives.** Words like *robust, powerful, elegant, seamless, flexible, comprehensive, simply,* and *production-grade* are banned on sight. A third paragraph belongs in design docs, not a `.go` file.

### Litmus test

If a doc comment sentence could appear verbatim in a generic SaaS onboarding guide, rewrite it until it could only be true of `sluice`.

```go
// Bad — generic filler:
// Package gate implements the core validation engine for sluice. It provides
// a flexible pipeline for running checks and processing LLM review results.

// Good — states the invariant and the boundary:
// Package gate adjudicates a committed git Change as a pure stdlib pipeline.
// Shape picks scrutiny weight (BandFloorOnly or BandReview); Decide requires
// both a green FloorResult and zero kept blocking Findings — token counts and
// tripwire flags never enter the verdict.
```

---

## 5. Testing standards

Tests communicate through failure: each test states one falsifiable claim, and a red output should name what broke without opening the test file.

### 1. Design for testability

- **External test package (`package foo_test`):** Write unit tests in `package gate_test` (and `gitrepo_test`, `tripwire_test`, etc.) against the exported API. When an unexported parser or helper genuinely warrants direct testing, expose a thin `XxxForTest` wrapper in `export_test.go` (`package foo`, compiled only during `go test`) rather than switching the test file into `package foo`.
- **Stdlib I/O seams:** Accept `io.Reader` / `io.Writer` (`bytes.Buffer`, `strings.NewReader` in tests) and `fs.FS` (`fstest.MapFS` in tests) wherever streams or directory walks are read or rendered.
- **Functional core, thin shell:** Keep `git` output parsing (`internal/gitrepo`) and AST diffing (`internal/tripwire`) in pure functions unit-tested against in-memory strings and `.txtar` archives; test the thin `os/exec` shells against throwaway `t.TempDir()` repositories.
- **Gate live network tests behind `//go:build integration`:** Default `go test -race ./...` must pass offline with `GEMINI_API_KEY` unset and zero tokens spent. Live calls against `gemini-4-neon` live in `*_integration_test.go` files headed by `//go:build integration`.

### 2. Table-driven tests and ACE names

- **Map-keyed tables (`map[string]struct{...}`):** Prefer map tables over slices so Go's randomized map iteration catches hidden order dependencies for free.
- **ACE subtest names:** Every map key is a complete **Action, Condition, Expectation** sentence — e.g. `"FilterEvidence drops blocking finding when quoted text mismatches HEAD line"`.
- **One behavior per test:** Split distinct claims into separate tests or subtests rather than chaining unrelated assertions.

### 3. Assertions and failure messages

- **Compare structs with `cmp.Diff(want, got)`** (`github.com/google/go-cmp/cmp`), keeping `(want, got)` in that exact order so `-` means missing expected state and `+` means unexpected actual state. Prefix every diff with the broken user-visible claim: `if diff := cmp.Diff(want, got); diff != "" { t.Errorf("FilterEvidence mismatch (-want +got):\n%s", diff) }`.
- **Fail fast on setup and unexpected errors:** Call `t.Fatal(err)` whenever an unexpected `err != nil` invalidates the remaining assertions.

### 4. Error testing

- **Separate want-error and want-success tests:** Never branch on `if tc.wantErr != nil` inside a single table loop when the two paths assert completely different postconditions — split them into two clean loops or functions.
- **Assert sentinels with `errors.Is(err, gate.ErrDirtyWorktree)`**, never by substring-matching `err.Error()`. Never discard an error with `_` in a test except on the single call whose error is irrelevant to a specific failure-injection setup.

### 5. Fixtures, `.txtar`, and goldens

- **`.txtar` for multi-file scenarios:** Store `Packet`, `FilterEvidence`, and `Tripwire` fixtures as readable `testdata/*.txtar` archives (`golang.org/x/tools/txtar`) holding `-- base/foo_test.go --`, `-- head/foo_test.go --`, and `-- head/foo.go --` instead of giant escaped Go string literals.
- **Fresh fixture constructors:** Never mutate a package-level `var` slice or map across parallel tests; build inputs via helper constructors (`validPolicy()`, `sampleChange()`). Use obviously fake placeholders (`"dummy-task"`) for fields that must not influence the assertion.
- **Hand-reviewed goldens:** Never add an `-update` flag that overwrites `testdata/*.golden` automatically. Write golden files with `0o600` permissions and annotate fixed-path fixture reads with `//nolint:gosec // G304: fixed testdata fixture path`.

### 6. The red-green loop

Write the test against a null or stub body first and watch it fail for the predicted reason — a test that passes against an empty `Decide` or `FilterEvidence` body detects nothing. Write the smallest body that turns it green, wire it into `cmd/sluice`, and refactor under `go test -race ./...`.
