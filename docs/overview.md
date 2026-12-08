# sluice: what it does, in one run

`sluice check` answers one question about a branch: is it ready to merge? It is a merge gate with one model call inside it, and the model can't pass a change the tests failed.

Read this first. [design.md](design.md) has the package boundaries and invariants, and [prior-art.md](prior-art.md) has where each idea came from.

## The two checks

A branch passes when both of these hold:

1. **The floor is green.** sluice runs the repo's verify command (`go test -race ./...` in this repo's `sluice.toml`) and reads its exit status. A red floor ends the run.
2. **No blocking finding survives.** When the diff is big enough or touches a risky path, sluice sends it to `gemini-4-neon` once and asks what's wrong with it. Any complaint that cites a line that isn't in the diff gets thrown out. One surviving blocking complaint vetoes the branch.

Small diffs skip the second check. With this repo's `sluice.toml`, "small" means under 80 changed lines and under 3 files, with nothing under `cmd/**`.

## Exit codes

| Code | Meaning |
|---|---|
| `0` | Pass |
| `1` | Veto: red floor, or a kept blocking finding |
| `2` | sluice couldn't run: dirty worktree, bad `sluice.toml`, a `*-latest` model name, no `GEMINI_API_KEY` when review is needed, or the API call failed |

A `2` never becomes a `0` or a `1`. If sluice couldn't look, it says it couldn't look.

## One run, top to bottom

This is pseudo-code for orientation. Each comment names the type or function that does the step.

```text
policy   := read sluice.toml                          // Policy
change   := read the git diff, merge-base..HEAD       // Change   (refuse a dirty tree → exit 2)
floor    := run the verify command                    // FloorResult
if floor is red:
    verdict = veto; skip everything below             // nothing sent to Gemini, 0 tokens

band := small diff and no risky paths?                // Shape → Band
if band is floor-only:
    verdict = pass; skip the model                    // note "reviewer (band=floor_only)"

flags    := deterministic checks on the diff          // []Tripwire → []Flag (hints only)
packet   := diff text with numbered HEAD lines        // BuildPacket → Packet
findings := one call to gemini-4-neon, no tools       // Reviewer → []Finding
kept     := drop findings citing lines that don't exist  // FilterEvidence
verdict  := floor green AND no kept blocking finding  // Decide → Verdict

save the whole run as JSON, print it, exit 0/1/2      // Record, RenderReport
```

Every type name in the design docs maps to one line of that flow.

## Glossary

| Name | What it is | What it never does |
|---|---|---|
| `Policy` | `sluice.toml` parsed into a struct | Hold secrets, or accept an empty or `*-latest` model |
| `Change` | The diff from `merge-base..HEAD`, plus the full text of each changed file at HEAD | Get built from a dirty worktree |
| `FloorResult` | Did the verify command pass, plus the tail of its output | Call a model |
| `Shape` / `Band` | Picks floor-only or review from the line count, file count, and `always_review` globs | Decide pass or fail |
| `Tripwire` / `Flag` | A deterministic check, such as "this diff weakened an existing test." Its flags go into the packet as hints | Veto anything |
| `Packet` | The prompt sent to Gemini: task line, floor summary, flags, and diff excerpts with HEAD line numbers (`L0088 \| + ...`) | Exceed `packet_budget_bytes`, or give the model tools |
| `Finding` | One complaint from the model: path, line, quoted text, claim, and a `Blocking` bool | Get re-graded by sluice |
| `FilterEvidence` | Keeps a finding only if its path is in the diff, its line exists at HEAD, and its quote matches that line | Drop a finding without recording why |
| `Decide` / `Verdict` | The pass/fail rule | Look at token counts, flags, or the policy |
| `Record` | Everything that happened in one run. It's saved as JSON and is the only thing the printed report reads | Disagree with what was printed |
| `NotChecked` | The list in `Record` of what this run didn't look at | Get left out of the report |

## What `decide.go` holds

It holds `Decide` and nothing else. The rule fits in a dozen lines. This sketch shows the shape but isn't in the repo yet:

```go
func Decide(floor FloorResult, kept []Finding) Verdict {
	if !floor.Green {
		return Verdict{Pass: false, Reason: "floor red"}
	}
	for _, f := range kept {
		if f.Blocking {
			return Verdict{Pass: false, Reason: "blocking finding"}
		}
	}
	return Verdict{Pass: true}
}
```

`Decide` gets its own file so a test in `internal/architecture` can parse it and prove it never mentions `Reviewer`, `Policy`, `Flag`, or `TokenUsage` (invariant I-2 in [design.md](design.md)). Nothing outside those two arguments can tip a merge decision, and an architecture test checks that.

## Why the code is split into packages

Code that touches the outside world (git, child processes, the network) lives in small edge packages. The rules live in `internal/gate` and take plain structs, so they can be tested without a repo, a process, or an API key.

| Package | Touches |
|---|---|
| `internal/gate` | Nothing. Stdlib only, all the rules above |
| `internal/policy` | The filesystem, to read `sluice.toml` |
| `internal/gitrepo` | `git` |
| `internal/execfloor` | The verify command's process |
| `internal/gemini` | The Gemini API, and is the only package that imports `google.golang.org/genai` |
| `cmd` | Wires the rest together and picks the exit code |

`internal/tripwire`, `internal/replay`, and `internal/architecture` come later. See [design.md](design.md) for the build order.
