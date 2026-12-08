# sluice: overview

`sluice check` is a pre-PR / pre-merge CLI gate. You run it on a clean git branch with a one-line description of the task:

```bash
sluice check -task "reject stale lease renewals when request epoch is older than current"
```

It runs the repository's test command (`verify` in `sluice.toml`) and, when the diff is large enough or touches a high-risk path, sends a bounded, line-numbered diff packet to `gemini-4-neon` in a single tool-less API call.

## Sample terminal output

### Passing small diff (`BandFloorOnly`, 0 model tokens)

```text
PASS  sluice check (band: floor_only, base: a1b2c3d, head: f4e5d6c)
Floor:  PASS (1.42s) — go test -race ./...
Review: skipped (18 changed lines across 2 files < 80 lines / 3 files)
Not checked:
  - reviewer (band=floor_only)
Record: .git/sluice/records/9f86d081884c7d65.json
```

### Vetoed diff (`BandReview`, 1 blocking finding kept, 1 hallucinated finding dropped)

```text
VETO  sluice check (band: review, model: gemini-4-neon, base: a1b2c3d, head: 89ab01c)
Reason: blocking finding
Floor:  PASS (2.18s) — go test -race ./...
Flags:  1
  - [loosened-test] internal/lease/renew_test.go:44 — TestRenew removed 1 t.Fatalf call while non-test .go changed

Blocking findings (1):
  1. internal/lease/renew.go:88
     > if req.Epoch < cur.Epoch {
     Task requires rejecting any epoch mismatch, not only older epochs; future epochs from an unverified token pass here.

Notes (0) | Dropped by evidence filter (1: 1 quote_mismatch) | Tokens: 3412 in / 198 out / 640 thought
Not checked:
  - omitted (generated): api/v1/lease.pb.go
  - tripwire blind spot (loosened-test): inspects changed *_test.go ASTs only; misses assertions loosened inside unchanged cross-file helpers
Record: .git/sluice/records/4b227777d4dd1fc6.json
```

## Exit codes

| Exit code | Meaning | Triggers |
|---|---|---|
| `0` | Gate passed | `Floor` passed AND zero kept blocking findings (or branch matched `never_branches`) |
| `1` | Gate vetoed the code | `Floor` exited non-zero, OR at least one kept `Finding` has `Blocking == true` |
| `2` | Harness refusal (`sluice` could not run) | Missing `-task`, dirty working tree, missing/invalid `sluice.toml`, empty or `*-latest` model ID, verify binary not found, missing `GEMINI_API_KEY` when `BandReview` runs, or Gemini API error |

## One run in 15 lines

```text
1. Load sluice.toml (or <git-common-dir>/sluice/sluice.toml) and validate Policy      -> failure exits 2
2. Verify git working tree is clean, then snapshot merge-base..HEAD into Change       -> dirty tree exits 2
3. Compute DiffHash = sha256(Policy + BaseSHA + HeadSHA + Task)
4. If <git-common-dir>/sluice/records/<DiffHash>.json exists (and no -no-cache), print it and exit 0 or 1
5. Shape(Change, Policy) -> BandSkipped | BandFloorOnly | BandReview
6. If BandSkipped: record "all checks (never_branches)", print PASS, exit 0
7. RunFloor(Policy.Verify) -> FloorResult                                             -> spawn error exits 2
8. If !FloorResult.Green: save Record (veto: "floor red"), print VETO, exit 1         -> 0 model tokens
9. If BandFloorOnly: save Record (pass, NotChecked: reviewer), print PASS, exit 0     -> 0 model tokens
10. Run Tripwires on Change -> []Flag (hints + parent/head test excerpts; never veto)
11. BuildPacket(Change, Policy, FloorResult, Flags) -> bounded Packet with L0001 line numbers
12. Call Reviewer (gemini-4-neon, Tools: nil, JSON schema) -> raw []Finding + TokenUsage -> API error exits 2
13. FilterEvidence(Change, raw) -> kept []Finding, dropped []DroppedFinding
14. Decide(FloorResult, kept) -> Verdict (Pass = Floor.Green && 0 kept blocking findings)
15. Save Record JSON, RenderReport(stdout, Record), exit 0 (Pass) or 1 (Veto)
```

## Where to go next

- **[build-guide.md](build-guide.md)** — Start here when writing code. Walks slice by slice from the current files in this repo, naming every file, stdlib function, edge case, and test command.
- **[design.md](design.md)** — Exact struct definitions, field tags, git commands, diff-numbering rules, prompt wire format, and JSON schemas.
- **[prior-art.md](prior-art.md)** — Background on the projects and books behind the design.
