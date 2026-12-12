# AGENTS.md

Operating contract, architectural guardrails, and Go house rules for `sluice`. Every contributor and coding agent (including harnesses that load `AGENTS.md` alone) works under this file.

`sluice` is a vendor-neutral coding-agent orchestrator written in Go: it dispatches and steers writer agents in isolated workspaces, enforces deterministic repository checks, runs repo-aware independent review across vendors, and feeds failures back through a bounded loop. Read **§1 (Scope & rejected directions)** and **§2 (Go house rules)** before editing code or running commands; **§§3–4** govern comments and tests.

---

## 1. Scope, safety, and rejected directions

- **Rejected Approaches (do not re-propose):**
  1. **Gate-only v0 (`sluice check` without worker orchestration):** An earlier draft stripped out task dispatch, writer spawning, steering, sandboxing, and retry loops, reducing `sluice` to a manual post-commit diff check. A harness that cannot spawn, steer, or iterate a writer agent misses the top of the funnel and is not a harness.
  2. **The 64 KB blind diff packet (`Tools: nil` over 3-line unified diff hunks):** Sending a reviewer model 64 KB of `--unified=3` diff excerpts with zero ability to read full files, inspect callers/callees, check interfaces, or read project invariants starves the reviewer of the exact cross-file context needed to catch broken wiring and invariant violations.
- **Ship wired and verified:** Once implementation begins, every new type or function lands with tests and live wiring, verified by `go test -race ./...` and `go vet ./...`. Unwired seams and dead code are defects.
- **Grow packages on demand:** Create an `internal/*` directory only when adding concrete code to it; never scaffold empty placeholder packages.
- **Pin models explicitly:** Every writer or reviewer model reference must use a concrete versioned identifier — never an empty string or a floating `*-latest` / unversioned alias.
- **Execution safety:** Never spawn unattended headless coding agents outside an approved workspace/sandbox boundary, and never pass permission-bypass flags (`--dangerously-skip-permissions` or vendor equivalents) on an unsandboxed host.

---

## 2. Go house rules

- **Modern Go (1.26+) across everything:** Write current Go stdlib idioms across production and test files. Use `errors.AsType[T]`, `sync.WaitGroup.Go`, `testing/synctest`, `context.WithoutCancel`, `any`, `min`/`max`/`clear`, `log/slog`, and generic `slices`/`maps` helpers. Pre-1.25 patterns (`interface{}`, `wg.Add(1)` goroutine boilerplate, `tc := tc` loop captures) are forbidden.
- **Top-down file order (stepdown rule):** Go has no forward-declaration requirement, so order every `.go` file from headline down to plumbing:
  1. `package` clause and package doc comment
  2. `import` block (stdlib, blank line, third-party)
  3. Package-level `const`, `var`, and sentinel errors
  4. Primary exported type
  5. Constructor immediately below its type
  6. Exported methods grouped by receiver in rough call order
  7. Unexported helpers placed below their first caller (never piled above exported entrypoints)
  In `cmd/sluice/main.go`, `main()` sits at the top and delegates immediately to `run(ctx, args, stdout, stderr) int`, followed by wiring helpers in execution order.
- **Errors:** Wrap with `%w`; check sentinels with `errors.Is`. Extract typed errors with `errors.AsType[T](err)` (for example, `if exitErr, ok := errors.AsType[*exec.ExitError](err); ok`) instead of the two-line `var target T; errors.As` dance. Combine multi-step cleanup or validation errors with `errors.Join`.
- **Return literal `nil` for nil errors:** Never return a typed-nil concrete pointer through an `error` interface.
- **Accept interfaces, return structs:** Define narrow consumer interfaces in the package that calls them, never beside the adapter that implements them.
- **`context.Context` first, never on a struct:** Pass `ctx context.Context` as the first parameter of every blocking or I/O function. Never store a context in a struct field or call `context.Background()` below `cmd/sluice` and tests.
- **Context decoupling only at lifecycle edges:** Leaf runners and clients obey cancellation on the `ctx` they receive. `context.WithoutCancel` paired with a bounded timeout is reserved for outermost cleanup paths.
- **Edge and `defer` errors get logged:** At outermost boundaries or inside `defer` cleanups where an error cannot be returned, log it via `slog.Warn` or `slog.Error` — never silence it with `_ =`.
- **Concurrency:** Run every test suite under `-race`. Launch tracked goroutines with `wg.Go(func() { ... })` and test time/concurrency determinism with `testing/synctest` instead of `time.Sleep`.
- **Tooling & modernizers:** Check signatures with `go doc` or `gopls` rather than guessing or blind text-replacing. Run `go fix` only as a reviewed diff, never as an automated pre-commit hook.
- **Justify every `//nolint:gosec`:** Name the rule ID and trust boundary on the same line, e.g. `//nolint:gosec // G304: path resolved under git common dir, never untrusted input`.

---

## 3. Comments and doc comments

Every exported identifier — package, type, func, const, var, and any struct field whose contract isn't self-evident from its name and type — carries a doc comment. Write for two readers who were absent when the code was designed: `pkg.go.dev`, and a maintainer returning cold months later with no context loaded. Either should be able to rebuild the abstraction from `go doc -all` without opening a function body.

Write the doc comment before the body. If it won't come out simple and complete, the design is the problem, not the prose.

### What belongs

1. **Start with the name, then the contract.** Begin `// Dispatch ...` (`// Package orchestrator ...` for a package) to satisfy `go doc`, then say what the identifier is or does as a caller sees it, without throat-clearing.
2. **Contract, not mechanism.** State what a caller can rely on: invariants, preconditions, errors, side effects. Never narrate how the body works. An internal fact belongs only if it creates an obligation for the caller; a comment that only makes sense by describing internals marks a shallow interface — fix the design.
3. **State the refusal boundary alongside the job.** Half of a type's contract is what it refuses to do; a reader should be able to spot an architectural violation from `go doc` alone.
4. **Size each comment to its level.** Package: one or two sentences on what it is for. Type: capabilities, limits, and how its methods work together, not each method's details. Func: behavior, then whichever arguments, returns, errors, and preconditions apply. A comment long relative to the body is the smell, not a long comment.
5. **Fields are nouns with a boundary.** Say what the value represents, then its boundary: units, inclusive or exclusive bounds, what the zero value or a missing entry means, who closes it, what a mutex guards. Not which code writes it. Godoc hides unexported fields, so their comments are for maintainers.
6. **Numbers and symbols over qualifiers.** Cite the real constant or field instead of words like "small," "conservative," or "bounded," and make it a doc link (`[MaxAttempts]`, `[store.RunStore]`) so the reader can follow it.
7. **Em-dash a known reason onto the fact.** When the task, an issue, the project notes, or the code says why, add it after an em-dash. Never invent one — a comment with no reason beats a guessed reason.
8. **One copy, then links.** Each detail lives at one level; everywhere else points at it with a doc link (`Routes are registered in [NewMux].`). A decision that spans packages goes where the next developer will look anyway (the end of the `const` block it extends) or in `docs/`, with a pointer by name.
9. **Implementation comments only where the code can't be made obvious.** Fix names and structure first. A block whose purpose still isn't obvious gets what it does and why, not how; a callback or handler says when it is invoked.

### What stays out

10. **No claims the code doesn't back.** A comment describes what the code does now. One that promises unwired or unwritten behavior is a defect, like dead code.
11. **No process or ticket shrapnel.** Omit milestone names, PR or issue numbers, and internal shorthand from source comments; state the rule itself in plain English and leave history to commit messages.
12. **No echoes.** Delete any comment a reader could write by glancing at the code beside it: one that restates the signature, explains a name with itself ("Set sets"), or teaches standard Go.
13. **Zero marketing adjectives.** Words like *robust, powerful, elegant, seamless, flexible, comprehensive, simply,* and *production-grade* are banned on sight.

"Obvious" is the reader's call: when a reviewer says a comment or the code it describes isn't obvious, fix it rather than argue.

---

## 4. Testing standards

Tests communicate through failure: each test states one falsifiable claim, and a red output should name what broke without opening the test file.

- **External test package (`package foo_test`):** Write unit tests against the exported API. When an unexported parser or helper genuinely warrants direct testing, expose a thin `XxxForTest` wrapper in `export_test.go` (`package foo`, compiled only during `go test`).
- **Stdlib I/O seams:** Accept `io.Reader` / `io.Writer` (`bytes.Buffer`, `strings.NewReader` in tests) and `fs.FS` (`fstest.MapFS` in tests) wherever streams or directory walks are read or rendered.
- **Functional core, thin shell:** Keep parsers, state machines, and policy checks in pure functions unit-tested in memory; test thin `os/exec` shells against throwaway `t.TempDir()` repositories and scripted fake CLIs/models.
- **Gate live network/vendor tests behind `//go:build integration`:** Default `go test -race ./...` must pass offline with zero API tokens spent.
- **Map-keyed tables (`map[string]struct{...}`)** with complete **Action, Condition, Expectation** subtest names.
- **Compare structs with `cmp.Diff(want, got)`** (`github.com/google/go-cmp/cmp`) in `(want, got)` order; call `t.Fatal(err)` on unexpected setup errors.
- **Separate want-error and want-success tests** and assert sentinels with `errors.Is`.
- **Hand-reviewed goldens & `.txtar` fixtures:** Never add an `-update` flag that overwrites `testdata/*.golden` automatically.
