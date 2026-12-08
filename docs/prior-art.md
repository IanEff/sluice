# sluice: prior art

Where each part of sluice came from, what we took, and where we departed. Most of the design is borrowed. The packet-only reviewer is the one untested bet, and it's ours.

Repos are cited by GitHub `owner/repo`, people only by GitHub username. Claims about another project come from reading it at the pinned SHA or on the date given, and may not match its current `main`.

## Repositories

### kojah/gohawk

https://github.com/kojah/gohawk, read at `d2ae6d8` on 2026-09-25. A Go static-analysis suite for concurrency and resource-lifetime bugs, built by `@kojah` with coding agents. Its edge was gates and an outside oracle, and better prompts had little to do with it. More of sluice comes from gohawk than from any other source.

| Taken | Lands in sluice as |
|---|---|
| An agent never grades its own work alone | The gate decides, using a reviewer from a different vendor than the usual authors |
| Every invariant is a test in `internal/architecture/` (25 conformance test files at `d2ae6d8`) | `internal/architecture`, I-1 through I-5 |
| No `panic`, `log.Fatal`, or `os.Exit` in library code (`AGENTS.md`) | I-5 |
| "A new check owes accepted fixtures first" (`23ffab5`): list how a check could be wrong, one fixture per predicted false positive | `Tripwire.BlindSpot()` plus required non-firing and firing `.txtar` fixtures |
| Read-only helper agents return evidence, never edits | Packet-only `Reviewer`, `Tools: nil`; `FilterEvidence` |
| Freeze the instrument during a measurement (binary hash, repo SHAs, scan profile) | Pinned model, frozen `Policy` in `internal/replay` |
| Measure recall on real bug fixes (`scripts/mine-race-fixes.py`) | The replay oracle in [design.md §8](design.md#8-how-well-know-it-works) |
| Handoffs state what isn't proven | `Record.NotChecked` |

Departure: gohawk's oracle is about 1,000 pinned foreign repos with human labels. sluice v0's oracle is one replay of known defects in one repo, which is far weaker and is all we have.

### cyberwitchery

https://github.com/cyberwitchery: `cwl-agents` at `ea73b21`, `alembic` at `5759e2c` (v0.13.0), `divinate` at `9054109`, `familiar` at `3e704b0`, all read 2026-11-05. A cron-driven contributor bot that runs Claude in tmux sessions and opens PRs across the org's repos.

| Taken | Lands in sluice as |
|---|---|
| Pin the model like a dependency. A floating `opus` alias changed the bot's output more than any prompt edit, with no commit to show for it | `Policy.Validate()` rejects `*-latest`; I-4 |
| Keep author and reviewer as separate identities | A reviewer from a different vendor; the gate sits outside the author's harness |
| Ship the agent's operating contract with the product, and test it (`alembic`) | `AGENTS.md` at the repo root, enforced by `internal/architecture` |
| Write domain invariants before the first agent PR (`divinate`'s day-one `AGENTS.md`) | `AGENTS.md` and its numbered invariants were written before any Go |

Not taken for v0: tmux sessions, cron dispatch, and the "any open PR pre-empts all new work" throttle. They belong to the worker side, which v0 leaves out.

### MaterializeInc/materialize and MaterializeInc/agent-skills

https://github.com/MaterializeInc/materialize and https://github.com/MaterializeInc/agent-skills, read 2026-11-18. A team harness of an `AGENTS.md` and skills kept in the monorepo and pruned on measurement.

| Taken | Lands in sluice as |
|---|---|
| Rule file and skills at vendor-neutral paths | `AGENTS.md` is the only contract file and stands on its own |
| Name the decisions an agent must hand back | `AGENTS.md` §1: scope expansions and new dependencies wait for maintainer approval |
| When an agent acts, say what it did and didn't do | `Record.NotChecked` |

Not copied: the builder containers run with skipped permissions and `@latest` models.

### IanEff/claude-plugins (private)

The `audit` plugin, v0.1.1, under `plugins/audit/`. sluice reimplements its ideas in Go and calls none of its code.

| Taken | Lands in sluice as |
|---|---|
| Audit at boundaries, never per turn; script-checkable things never go to a model | `sluice check` as a single pre-merge command |
| Floor-only below 80 lines and 3 files; `always` globs | `Shape`, `max_floor_only_lines`, `max_floor_only_files`, `always_review` |
| Verify command with its exit status read directly (`scripts/floor.sh`) | `internal/execfloor` |
| Diff packet with a content hash (`scripts/packet.sh`) | `Change.DiffHash`, `BuildPacket` |
| Drop findings whose `path:line` doesn't resolve (`scripts/check-evidence.sh`) | `FilterEvidence`, with recorded drop reasons |
| Records under `$(git rev-parse --git-common-dir)/audit/records/<diff-hash>.md` | `<git-common-dir>/sluice/records/<DiffHash>.json` |
| Policy lookup: tracked file at the root, then the git common dir | `sluice.toml`, then `<git-common-dir>/sluice/sluice.toml` |
| "The stamp lists what wasn't checked" | `NotChecked` |
| The 2026-09-28 thump replay (`plugins/audit/calibration/2026-09-28-thump-replay.md`) | The baseline in [design.md §8](design.md#8-how-well-know-it-works) |

Departures: shell scripts become Go; Markdown records become one JSON `Record`; a Claude subagent with Read, Grep, and gopls becomes one tool-less `gemini-4-neon` call.

### IanEff/thump

https://github.com/IanEff/thump. An agentic SRE project, now parked, whose commits with known defects are the replay subject. Its failure taught the rule that runs through all of this: a system graded only by instruments its own author wrote will optimize those instruments forever. sluice's oracle therefore has to be defects someone else confirmed.

## Books

- **The Power of Go: Tools** (bitfield; examples at https://github.com/bitfield/tpg-tools). The chapter on commands splits an `os/exec` wrapper into a pure parser and a thin runner. That's the shape of `gitrepo` and `execfloor`. `testscript` CLI testing comes from the same book.
- **Agentic Reliability Engineering**, ch. 8, "From Change to Confidence: Agentic Delivery Pipelines" (early release). It splits readiness gates from risk shapers: a readiness gate is a conjunction of minimums where one weak dimension vetoes, a shaper picks an operating mode, and the two never blend. `Decide` is the gate and `Shape` is the shaper. Departure: the book's shaper is a graded risk score feeding a band map. sluice's has two bands, picked from line count, file count, and globs.

## Other sources

- **Ask HN: How to deal with shipping AI-written code you don't understand?** https://news.ycombinator.com/item?id=50151036. One commenter's model rewrote a failing test to match a feature push, and a regression shipped. That's the origin of `LoosenedTest`.
- **Google's Gemini API model documentation**, checked 2026-12-07, for the `gemini-4-neon` model ID and structured-output support.

## Dependencies

| Module | Repo | Used for |
|---|---|---|
| `github.com/BurntSushi/toml` | https://github.com/BurntSushi/toml | Decoding `sluice.toml` (in `go.mod` today) |
| `google.golang.org/genai` | https://github.com/googleapis/go-genai | The `gemini-4-neon` call, inside `internal/gemini` only (planned) |
| `github.com/google/go-cmp` | https://github.com/google/go-cmp | `cmp.Diff` in tests (planned) |
| `golang.org/x/tools/txtar` | https://github.com/golang/tools | `.txtar` fixtures (planned) |
| `github.com/rogpeppe/go-internal/testscript` | https://github.com/rogpeppe/go-internal | CLI tests (planned) |
