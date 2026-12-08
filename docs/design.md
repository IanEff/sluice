# sluice v0: design

A merge gate with a pure Go core and four thin adapters around it. v0 ships two commands, `sluice check` and `sluice replay`. It has no workers, no orchestration, and no agent loop. [overview.md](overview.md) walks through one run in plain terms; this document holds the boundaries and the reasons for them. [prior-art.md](prior-art.md) lists every source with what was taken and where we departed.

The two sections that carry weight are **the pipeline** and **the invariants**. The rest explains them.

## Contents

1. [What v0 bets on](#1-what-v0-bets-on)
2. [Exit contract](#2-exit-contract)
3. [The pipeline](#3-the-pipeline)
4. [Packages](#4-packages)
5. [Abstractions by Go kind](#5-abstractions-by-go-kind)
6. [Four joints that break if done naively](#6-four-joints-that-break-if-done-naively)
7. [Invariants](#7-invariants)
8. [How we'll know it works](#8-how-well-know-it-works)
9. [Build order](#9-build-order)
10. [Out of scope](#10-out-of-scope)
11. [Open questions](#11-open-questions)

## 1. What v0 bets on

The reviewer gets a bounded packet and no tools. sluice's ancestor, the `audit` plugin in IanEff/claude-plugins (private), runs a Claude subagent with Read and Grep over the repo. Its 2026-09-28 calibration replay against IanEff/thump caught 2 of 4 known defects plus 2 partials and 1 miss, with 0 noise, for 1.23M tokens over 10 audits. Every grader in that replay was Claude grading Claude-written code.

v0 replaces it with one plain API call to `gemini-4-neon`, `Tools: nil`, structured JSON output. That's cheaper, vendor-neutral, and runs with no agent runtime underneath. It gives up repo exploration: whatever a defect needs from outside the packet, the reviewer can't see. §8 measures what that costs. If a defect class can't be caught from the packet, we write the gap down rather than adding a tool loop.

Two rules come straight from the audit plugin's design and decide most of the shape:

- Audit at boundaries, never per turn. `sluice check` runs before a PR or merge, not after every edit.
- Anything a script can check never goes to a model. Tests, line-number resolution, and the loosened-test check are all code.

## 2. Exit contract

| Code | When | Note |
|---|---|---|
| `0` | `Record.Verdict.Pass == true` | |
| `1` | `FloorResult.Green == false`, or at least one kept `Finding` with `Blocking == true` | A code veto |
| `2` | Dirty worktree, missing or invalid `sluice.toml`, empty or `*-latest` model, `GEMINI_API_KEY` unset when `BandReview` needs it, or an upstream API failure | A harness refusal. Never rounded to `0`, never reported as `1` |

The split between `1` and `2` matters to whatever calls sluice. A `1` says the change is wrong, and a `2` says sluice couldn't tell.

## 3. The pipeline

```text
  sluice.toml  (fallback: <git-common-dir>/sluice/sluice.toml)
       │
       ▼
  Policy.Validate() ──(empty / "*-latest" model)──────────────────────► exit 2
       │
       ▼
  gitrepo.LoadChange(merge-base..HEAD, task) ──(dirty worktree)──────► exit 2
       │
       ▼
  Change {BaseSHA, HeadSHA, DiffHash, Files[HeadLines, BaseSource]}
       │
       ├──► Shape(Change, Policy) ──► Band {FloorOnly | Review}
       │
       ├──► execfloor.RunFloor ──► FloorResult ──(red)───────────────────────┐
       │                              │ (green, BandFloorOnly) ──────────────┤
       │                              ▼ (green, BandReview)                  │
       ├──► []Tripwire.Check ──► []Flag   (hints; never veto)               │
       │                              ▼                                      │
       ├──► BuildPacket ──► Packet   (L0001-numbered HEAD lines,             │
       │                              budget-capped, Omitted[] recorded)     │
       │                              ▼                                      │
       │                   Reviewer.Review ──► []Finding, TokenUsage         │
       │                              ▼                                      │
       └──► FilterEvidence ──► kept []Finding, dropped []DroppedFinding      │
                                      ▼                                      ▼
                              Decide(FloorResult, kept) ◄────────────────────┘
                                      ▼
                                   Record ──► <git-common-dir>/sluice/records/<DiffHash>.json
                                      └─────► RenderReport(stdout, Record) ──► exit 0 | 1
```

The stages:

1. **Validate and load.** Read `sluice.toml` from the repo root, falling back to `<git-common-dir>/sluice/sluice.toml` so a fork can carry policy without committing it. The fallback order is the audit plugin's `AUDIT.md` lookup, minus its untracked-file option. Reject an empty model or any `*-latest` alias: cyberwitchery's study found a floating `opus` alias changed its bot's output more than any prompt edit did, with no commit to show for it. Refuse a dirty worktree (§6.1). Return a cached `Record` if one exists for this `DiffHash`.
2. **Shape.** Generated files don't count. Any path matching `always_review` forces `BandReview`. Otherwise the change is `BandFloorOnly` when it's under `max_floor_only_lines` (80) and `max_floor_only_files` (3). Those thresholds are the audit plugin's, set there because a cold-started reviewer on a 3-line edit was all cost.
3. **Floor.** Run `Policy.Verify` in its own process group with a timeout, and read the exit status directly. Piping the command would let the pipe's exit status mask the test's. A red floor stops the run: exit `1`, zero tokens, `"reviewer (floor_red)"` in `NotChecked`. A green floor on `BandFloorOnly` stops too: exit `0`, `"reviewer (band=floor_only)"` in `NotChecked`.
4. **Tripwires.** Deterministic checks that emit `[]Flag` for the packet. The first is `LoosenedTest` (§6.3). Each tripwire declares a `BlindSpot()`, and every active blind spot is written to `NotChecked`.
5. **Packet.** Task line, floor summary, flags, and diff excerpts with every HEAD line pre-numbered, capped at `packet_budget_bytes` (65536). Files cut for budget or marked generated go to `Packet.Omitted` and from there to `NotChecked`.
6. **Review.** One call to `gemini-4-neon` with `Tools: nil` and a JSON `ResponseSchema` for `[]Finding` (`path`, `line`, `quote`, `claim`, `blocking`). Google's Gemini API model docs, checked 2026-12-07, list `gemini-4-neon` as a stable model ID with structured output support.
7. **Filter evidence.** Keep a finding only if its path is in the `Change`, `1 <= line <= len(HeadLines)`, and its trimmed quote matches that line. Dropped findings stay on `Record.Dropped` with a reason: `missing_file`, `line_oob`, or `quote_mismatch`. The audit plugin's `check-evidence.sh` does this in shell. Both come from gohawk's practice of read-only helper agents whose output is evidence the main agent can check.
8. **Decide and record.** `Pass = floor.Green && no kept finding has Blocking`. The record is written to `<git-common-dir>/sluice/records/<DiffHash>.json`, which every worktree shares and git never tracks, and the terminal report is rendered from that same `Record`.

Stage 8 is a readiness gate in the sense of *Agentic Reliability Engineering*, ch. 8: a conjunction of minimums where one weak dimension vetoes. Stage 2 is that chapter's risk shaper, which picks how much scrutiny to apply and never decides readiness. The chapter's point is that the two must never blend. In sluice that means a score, a flag count, or a token total can't pull a red floor back to green.

## 4. Packages

| Package | Owns | Refuses |
|---|---|---|
| `cmd` | Flags, signal context, policy fallback, record cache, exit codes | Domain branching, diff parsing, SDK calls |
| `internal/gate` | `Change`, `Packet`, `Record`, `Shape`, `BuildPacket`, `FilterEvidence`, `Decide`, `RenderReport`, the `FloorRunner`/`Tripwire`/`Reviewer` interfaces, `FakeReviewer`, `Check` | Third-party imports, `os/exec`, filesystem writes, network I/O |
| `internal/policy` | Decoding `sluice.toml` (`github.com/BurntSushi/toml`) and validating it | Anything past "is this policy usable" |
| `internal/gitrepo` | Clean-tree check, `merge-base..HEAD` diff, `BaseSource`, 1-based `HeadLines` | Mutating git state |
| `internal/execfloor` | Running `Verify` with `Setpgid: true`, a timeout, direct exit-code capture, and a fixed-size output tail | Shell pipes; calling a model |
| `internal/tripwire` | `go/parser` + `go/ast` checks emitting `[]gate.Flag`, each with a `BlindSpot()` | Vetoing a change |
| `internal/gemini` | The `gate.Reviewer` adapter for `gemini-4-neon` | Letting `google.golang.org/genai` types past its return values |
| `internal/replay` | Running a frozen `Policy` and a set of keyed changes through `gate.Check`, then scoring against an answer key | Being imported by `gate` or by the `check` path |
| `internal/architecture` | `go test` conformance checks for I-1 through I-5 | Production code |

The functional-core/imperative-shell split, and the rule that a wrapper around an external process becomes a pure parser plus a barely-tested runner, are from *The Power of Go: Tools* (bitfield; code at bitfield/tpg-tools), in its chapter on commands. Interfaces live in `gate`, the package that consumes them, and never beside their adapters.

## 5. Abstractions by Go kind

Four value structs, five pure functions, three interfaces, and one outer driver.

### Value structs

| Struct | Job | Never |
|---|---|---|
| `Policy` | Model, base branch, verify command, shape thresholds, `always_review` globs, packet budget | Holds a secret, or validates with an empty or `*-latest` model |
| `Change` | Frozen `merge-base..HEAD`: SHAs, task line, `DiffHash`, and per-file hunks, `Generated`, `BaseSource []byte`, `HeadLines []string` | Comes from a dirty tree |
| `Packet` | The reviewer's whole view of the change, plus `Omitted[]` | Exceeds `PacketBudgetBytes` |
| `Record` | The run: provenance (model, policy, SHAs, `DiffHash`), `Band`, `FloorResult`, `Flags`, kept and dropped findings, `TokenUsage`, `NotChecked`, `Verdict` | Splits truth with any second report struct |

### Pure functions (in `internal/gate`)

| Function | Signature |
|---|---|
| `Shape` | `Shape(c Change, p Policy) Band` |
| `BuildPacket` | `BuildPacket(c Change, p Policy, floor FloorResult, flags []Flag) Packet` |
| `FilterEvidence` | `FilterEvidence(c Change, raw []Finding) (kept []Finding, dropped []DroppedFinding)` |
| `Decide` | `Decide(floor FloorResult, kept []Finding) Verdict` |
| `RenderReport` | `RenderReport(w io.Writer, r Record) error` |

### Interfaces (declared in `internal/gate`)

| Interface | Method | Implemented in |
|---|---|---|
| `FloorRunner` | `RunFloor(ctx, root string, cmd []string) (FloorResult, error)` | `internal/execfloor` |
| `Tripwire` | `Name() string`, `BlindSpot() string`, `Check(Change) []Flag` | `internal/tripwire` |
| `Reviewer` | `Review(ctx, model string, p Packet) ([]Finding, TokenUsage, error)` | `internal/gemini`, and `gate.FakeReviewer` for tests |

### Outer driver

`internal/replay` runs frozen inputs through `gate.Check` and scores the records: caught, partial, missed, noise, dropped count, total tokens. Freezing the instrument for a whole batch is gohawk's practice, where the audit binary hash, the repo SHAs, and the scan profile stay pinned during a measurement.

## 6. Four joints that break if done naively

### 6.1 Dirty-tree skew

`execfloor` runs tests against the files on disk, while `gitrepo` reads the committed diff. With uncommitted edits present, the floor would test one tree and the reviewer would judge another. sluice refuses a dirty worktree with exit `2`. An explicit `--worktree` mode that snapshots disk files into `Change` is an open question (§11).

### 6.2 Line numbers the model can't miscount

A reviewer without a Read tool has to compute line numbers from `@@ -a,b +c,d @@` hunk headers, and models get that arithmetic wrong. `FilterEvidence` would then drop real findings for citing the wrong line. `BuildPacket` stamps each added and context line with its HEAD line number (`L0088 | + if req.Epoch < cur.Epoch {`) and marks deleted lines `    - | - ...`, so the model copies a number instead of computing one.

### 6.3 The loosened-test tripwire

The shape to catch: a diff changes non-test code and also weakens an existing `*_test.go` so the test fits the new code. The idea came from an Ask HN thread on shipping AI-written code (https://news.ycombinator.com/item?id=50151036), where a model rewrote a failing test to fit a feature and a regression shipped.

`LoosenedTest` fires only when non-test `.go` files and an existing test file change together. It parses `BaseSource` and the HEAD text with `go/parser` and compares matching `Test*` functions for fewer `t.Fatal*`/`t.Error*`/`t.Fail*` calls, removed or inverted error guards, shrunk table literals, or `want*`/`expect*` literals changed. Renamed helpers and moved functions shouldn't fire. It flags and never vetoes, because real refactors touch tests too. Telling a renamed helper from a looser assertion cheaply is still unproven.

### 6.4 `NotChecked` and the cache

A pass that doesn't say what it skipped is a new way to lie about green. `Record.NotChecked` collects every skipped stage, every omitted path, and every active blind spot, and `RenderReport` prints it. That's the audit plugin's "the stamp lists what wasn't checked" rule, which in turn is gohawk's L9: handoffs state what isn't proven.

The record cache is keyed by `DiffHash`, so re-running `sluice check` on an unchanged change and policy costs zero tokens.

## 7. Invariants

Each one is a `go test` in `internal/architecture`, following gohawk, whose `internal/architecture/` held 25 conformance test files at `d2ae6d8`. A review can cite these by number.

1. **I-1 · Vendor quarantine.** Only `internal/gemini` (and `cmd` transitively) imports `google.golang.org/genai`. `internal/gate` imports the standard library alone.
2. **I-2 · Gate purity.** `Decide` compiles over `(FloorResult, []Finding)` and references none of `Reviewer`, `Policy`, `Flag`, or `TokenUsage`.
3. **I-3 · Red-floor short-circuit.** With a red `FloorResult`, `Check` makes zero `Reviewer` calls (`FakeReviewer.Calls == 0`) and records `"reviewer (floor_red)"` in `NotChecked`.
4. **I-4 · Frozen provenance, one output.** `Policy.Validate()` rejects `""` and `*-latest`. Every serialized `Record` carries model, policy, both SHAs, and `NotChecked`. `RenderReport` reads only `Record`.
5. **I-5 · Tripwire honesty and library termination.** Every registered `Tripwire` returns a non-empty `BlindSpot()` and ships one non-firing and one firing `.txtar` fixture. No package outside `cmd` calls `panic`, `log.Fatal`, or `os.Exit`.

I-5's fixture rule is gohawk's "a new check owes accepted fixtures first" (commit `23ffab5`): list how a check could be wrong before writing it, and turn each predicted false positive into a fixture. The library-termination rule is from gohawk's `AGENTS.md`.

## 8. How we'll know it works

The oracle is the audit plugin's 2026-09-28 replay over IanEff/thump commits with known defects. The baseline to beat is Sonnet with tools: 2 of 4 caught, 2 partials, 1 miss, 0 noise, 1.23M tokens over 10 audits. The replay's checklist names thump's incidents, which hints at the answers, so sluice's replay uses a copy with the names stripped. Measuring recall against real defects someone else confirmed is gohawk's L2; its `scripts/mine-race-fixes.py` replays checks against the pre-fix revision of real bug fixes.

**Kill criterion (draft, not yet agreed).** If after two sittings the packet-only reviewer catches fewer known defects than the baseline, or produces any noise, stop. Keep `audit` as it is, write down what the missing tools cost, and don't add an agent loop to rescue it.

## 9. Build order

Proposed, smallest end-to-end path first:

1. **Walking skeleton.** `sluice check` reads `sluice.toml`, runs the verify command, and exits `0` or `1`. That needs `Policy`, `FloorResult`, `Decide`, a minimal `execfloor`, and `cmd`.
2. **`Record` and `RenderReport`.** The run becomes a struct, gets printed from that struct, and gets cached under `<git-common-dir>/sluice/records/`. CLI tests use `testscript` (rogpeppe/go-internal).
3. **`gitrepo` and `Shape`.** Real diffs, the clean-tree refusal, floor-only vs. review.
4. **`BuildPacket`, `FilterEvidence`, `FakeReviewer`.** The review path, proven in memory against `.txtar` fixtures before any network call.
5. **`internal/gemini`.** The live adapter, behind `//go:build integration`.
6. **`tripwire.LoosenedTest`, `internal/replay`, and the calibration run.**

`internal/architecture` grows alongside: each invariant's test lands with the code it protects.

## 10. Out of scope

Worker dispatch, tmux or terminal orchestration, container sandboxes, task-file schemas, multi-turn reviewer loops, repo-exploration tools on `Reviewer`, and swapping vendors on the writing side. Each needs an explicit yes before it's built.

## 11. Open questions

- **Where `Policy` lives.** It's in `internal/policy` today, which imports `github.com/BurntSushi/toml`. `Shape` and `BuildPacket` in `internal/gate` take a `Policy`, and I-1 says `gate` imports stdlib only, so `gate` can't import `internal/policy`. One fix: declare the `Policy` struct in `gate` (struct tags need no import) and have `internal/policy` decode into `gate.Policy`.
- **`--worktree` mode** in v0, or after the replay.
- **The kill criterion** in §8 needs to be agreed or rewritten.
