# What makes a change ready for human review?

**Accepted design, partly built.** [Design §§3–7](design.md#3-run-lifecycle) describe the running loop. The work IDs below match the [implementation handoff](https://github.com/IanEff/sluice/pull/1#issuecomment-7778902838). A1–A3 and B1 describe the current binary; everything else here is still the plan. Finish the single-worker evaluation and recovery work before adding parallel dispatch.

`needs_human` should tell the operator which change was evaluated, what passed, what the independent reviewer found and what remains uncertain. It is not a claim of correctness or permission to merge. A failure should tell the operator whether to change the code, fix the environment or make a decision about retrying.

## Evaluation sequence

```mermaid
flowchart TD
    P[Check prerequisites for both roles and the floor] --> B[Provision and verify BaseSHA]
    P -->|Prerequisite missing| H[Report why evaluation could not complete]
    B -->|Red or unavailable| H
    B -->|Green| W[Steer writer from known checkpoint]
    W --> C{Checkpoint decision}
    C -->|No change or scope violation| V[Code or policy veto]
    C -->|Accepted| F[Verify candidate SHA]
    F -->|Could not evaluate| H
    F -->|Check failed| R{Repair budget left?}
    F -->|Green| I[Independent review of base to candidate]
    I -->|Inconclusive| H
    I -->|Verified blocking finding| R
    R -->|Yes| W
    R -->|No| V
    I -->|Approval with no kept blockers| N[Present evidence to human]
```

These are decisions, not proposed names for persisted states. Infrastructure failures can stop any stage. Never send a harness failure to the writer as a repair instruction.

## Execution and failure attribution (A1–A3)

`internal/executor` replaced the caller-facing `Confiner.Wrap` for live turns and verification. The policy renderers stay behind it; no guest backend was added.

| Owner | Responsibility |
|---|---|
| CLI | Select execution environment and wire consumers. |
| Vendor adapter | Declare role requirements, select arguments for the confirmed mode, specify login needs and interpret vendor output. |
| Verifier | Specify ordered checks, shared deadline, bounded output tail and short-circuit rules. |
| Executor | Prepare workspace view, executable, environment and scratch; start and supervise the intended command; capture output, cancel, clean up and report what ran. |
| Pure engine | Decide whether the result warrants repair, review, refusal or human attention. No backend or subprocess knowledge. |

The outcome must distinguish setup failure, command-start failure, completed pass or failure, deadline expiry and caller cancellation. A wrapper exit code alone cannot establish that the check ran. Unknown origin is infrastructure failure (exit `2`). Keep timeout distinct from a completed red check and cancellation distinct from either.

**Timeout policy.** A verify check or writer turn that started and then ran past its deadline spends a repair attempt; at `max_attempts` it halts as code (exit `1`). The writer's partial edits are discarded and the next prompt says it ran out of time. A deadline reached before the first command started is infrastructure failure; one that earlier verify commands used up is a failed check. A command killed by a signal sluice did not send ran and failed. A reviewer timeout halts as infrastructure failure.

**Regression:** use the same nonzero exit for a wrapper that fails before launching the check and for a check that runs and fails. The first halts at verification with `HaltInfra`, unchanged checkpoint and attempt, no reviewer or further writer. The second permits repair and ends in exit `1` at the cap. Exercise cancellation, deadline, output bounds and cleanup through both scripted and real process tests.

## Baseline and prerequisites (C1)

Before spending writer tokens, check the known prerequisites of **both** roles and the floor without paid invocations. State what the repository must provide: toolchain, cached dependencies, generated inputs, service fixtures and writable output locations. Report incompatible requirements rather than silently weakening checks. Preflight cannot guarantee later service availability.

Run the configured checks on the clean `BaseSHA` under the same execution contract as the candidate. Store that result separately from attempt 1. A failing base and a floor that could not start need different explanations; neither spends an attempt or vetoes the task's code. A green baseline makes a later failure comparable, not proof of causation. Test missing reviewer prerequisites, red and unavailable baselines, green base followed by candidate repair, and reuse versus invalidation after restart.

## Four separate policies (C3)

| Question | Decision |
|---|---|
| What work did the person authorize? | Task goal and declared path ownership. |
| What can the process do while it runs? | Role and backend execution policy. This is not an exact implementation of logical globs; see [design §7](design.md#7-the-kernel-sandbox). |
| What changes may enter the branch? | The workspace checks the resulting Git changes against `FileMask` before accepting a checkpoint. |
| Does the accepted change meet the goal? | Independent review of the actual diff, repository context and task, after deterministic checks. |

### Evidence of support

Each cell names what exists, and a dash means nothing does. Only a CI log or a recorded run counts. A skipped test is not a pass, and an adapter test proves wiring, not live capability.

Column meanings:

- **Rendered args:** unit tests on the argument list or profile text sluice builds, with nothing executed.
- **Doubles:** the scripted fake agent or a scripted verdict stands in for the vendor.
- **Real backend:** the kernel sandbox actually ran. CI means the `ci` (Ubuntu, bwrap) or `seatbelt` (macOS) job in [ci.yml](../.github/workflows/ci.yml), which sets `SLUICE_REQUIRE_SANDBOX=1` so a missing sandbox fails instead of skipping.
- **Live vendor:** a real CLI turn, run by hand under the sandbox.
- **End to end:** a full write, verify, review run on a real repository.

| Backend | Vendor | Role | Rendered args | Doubles | Real backend | Live vendor | End to end |
|---|---|---|---|---|---|---|---|
| Seatbelt (macOS) | codex | writer | yes | yes | CI, and local | canary, CLI 0.178.0, 12 of 12 escapes blocked; cross-vendor runs below | codex reviewing: one forced repair passed (2026-12-16, `allow_same_vendor`); claude reviewing: one repair passed (2026-12-19) |
| Seatbelt (macOS) | codex | reviewer | yes | yes | CI, and local | same canary run as above; cross-vendor run below (2026-12-21) | codex writing (2026-12-16, `allow_same_vendor`); claude writing: reviewed both attempts on this repository, halted on a veto (2026-12-21) |
| Seatbelt (macOS) | claude | writer | yes | yes | CI, and local | cross-vendor run on this repository below (2026-12-21) | codex reviewing: one repair, checks green, halted on a review veto (2026-12-21); no approval yet |
| Seatbelt (macOS) | claude | reviewer | yes | yes | CI, and local | cross-vendor run below (2026-12-19) | codex writing: approved after one repair, toy repository (2026-12-19) |
| Seatbelt (macOS) | agy | writer | yes | yes | CI, and local | never run | none |
| Seatbelt (macOS) | agy | reviewer | yes | yes | CI, and local | never run | none |
| bubblewrap (Linux) | codex | writer | yes | yes | CI | none | none |
| bubblewrap (Linux) | codex | reviewer | yes | yes | CI | none | none |
| bubblewrap (Linux) | claude | writer | yes | yes | CI | none | none |
| bubblewrap (Linux) | claude | reviewer | yes | yes | CI | none | none |
| bubblewrap (Linux) | agy | writer | yes | yes | CI | none | none |
| bubblewrap (Linux) | agy | reviewer | yes | yes | CI | none | none |

Read the "Real backend" column as one fact per OS, not per vendor: the kernel tests run commands through the sandbox and never start a vendor CLI. What they cover:

| Job | Runs | Does not run |
|---|---|---|
| `ci` on Ubuntu with bubblewrap installed | Policy enforcement under real `bwrap` (`TestDetect_KernelEnforcement`), the verify floor (`TestFloorRunFloor_KernelSandbox`), and the executor trampoline: the status descriptor survives `--unshare-pid`, and a command killed by a signal reports 128 plus the signal (`TestHostRun_KernelSandbox`, `TestHostRun_KernelSandboxStatusAndSignals`) | Seatbelt-only subtests: they skip on Linux, by name, and the job accepts only those skips |
| `seatbelt` on macOS | The same tests under `sandbox-exec`, with no skip accepted | The live canary (it needs a vendor login) and the adapter tests (they need the vendor CLIs installed). Both carry the `integration` tag and stay local-only |

CI runs on a hosted runner that is not the author's machine, so a pass there shows the backend works on that image and nothing more. The Ubuntu job installs `bwrap` itself and lifts the AppArmor limit on unprivileged user namespaces to do it.

What is not covered by anything above:

- **Failure attribution.** Executor, verify and engine tests show that a wrapper exiting before the trampoline halts as infrastructure while the same exit code from a check that ran is repaired. The CLI test covers a missing executable, not a failing wrapper. No live evidence on Linux.
- **Cross-vendor.** Only codex writing with claude reviewing has ended in approval, on a toy repository. The one run on this repository (claude writing, codex reviewing) went through a repair and both reviews, and halted on a veto.
- **Linux, live.** No vendor turn has run under `bwrap`.

The fake agent exercises offline repair, citation filtering, refusal and resume. It says nothing about model quality.

### Live cross-vendor runs

All ran on macOS under Seatbelt with every turn confined. The two runs of 2026-12-19 used a toy repository, and their records name neither the macOS version nor the `sluice` commit. The run of 2026-12-21 was on this repository, with `sluice` ae3ad5a on macOS 15.8.3.

| Writer | Reviewer | Result |
|---|---|---|
| codex, `gpt-6-luna`, `codex-cli 0.178.0-alpha.5` | claude, `claude-sonnet-5-5`, Claude Code 2.1.353 | `needs_human`: attempt 1 failed verify, attempt 2 passed and was approved with one non-blocking finding about the diff |
| claude, `claude-sonnet-5-5`, Claude Code 2.1.353 | codex, `gpt-6-luna`, `codex-cli 0.178.0-alpha.5` | halted on attempt 1, `writer produced no changes`: Claude Code refused to edit under `.git` |
| claude, `claude-sonnet-5-5`, Claude Code 2.1.353 | codex, `gpt-6-luna`, `codex-cli 0.178.0-alpha.5` | 2026-12-21, refusing `agy` (#60): both attempts passed the checks, both reviews said `revise`, halted at the attempt cap. The second review's blockers were on lines already in the first diff ([#65](https://github.com/IanEff/sluice/issues/65)), and the first declared a truncated diff and was acted on anyway ([#66](https://github.com/IanEff/sluice/issues/66)) |

An earlier codex-writes run that day was approved by a claude reviewer that could not read the diff. A confined claude reviewer has since been given `git diff`, `git log` and `git show` ([design §7](design.md#what-was-built)), and the finding in the first row refers to the diff. Both 2026-12-19 runs also predate the move of worktrees out of `.git`. The claude writer of 2026-12-21 ran after it and edited without refusal.

Record the OS, backend, role, CLI version and pinned model for every live run. Before closing v0.1, demonstrate a live cross-vendor task including repair on this repository. Paid runs require explicit approval and the `integration` build tag. [testdata/smoke/README.md](../testdata/smoke/README.md) builds the live smoke rounds and a free login check, marks which commands are paid, and says how to read their results.

## Measuring review quality (C2)

A matching quote establishes that a cited line exists. It does not establish that the claim is correct or that an approving reviewer inspected the change. Demonstrate access to the actual diff **and unchanged callers** for each advertised reviewer configuration. Missing essential access makes review inconclusive; a checklist or valid JSON cannot substitute for that capability. The loop acts on the reviewer's own `access` field ([design §6](design.md#review-is-repo-aware)), which catches a reviewer that says it was blind, not one that does not notice.

Build small, hand-reviewed repositories with compiling defects and clean controls. Include wrong caller wiring, an unused parsed option, a cross-package contract regression, incorrect retry accounting, an omitted acceptance criterion and a reintroduced rejected design. Specify expected defects and acceptable evidence locations before scoring. Accept equivalent substantiated findings, not just expected wording.

Test scoring offline with scripted verdicts. Report detections and misses against known defects, false positives on controls, dropped citations, invalid responses and declared gaps separately. Preserve sample counts, fixture revision, prompt, model and CLI versions so changes can be compared. Do not count an unavailable review as a clean result. These measurements describe the configuration, not a guarantee about an individual approval.

### What is built

`internal/reviewscore` scores a reviewer's verdict against fixtures in `testdata/reviewfixtures/`. Each fixture directory holds a `base/` and a `head/` Go module (both compile; a test builds them), and a `fixture.json` with the task goal, any steering files, and the expected findings. An expected finding is a list of acceptable locations (path plus an inclusive line range in `head/`). A finding counts as a detection when it cites one of them; wording is never compared. One finding detects at most one defect.

Shipped defect fixtures: wrong caller wiring, a parsed-but-unused option, a cross-package contract regression, off-by-one retry accounting, an omitted acceptance criterion, a reintroduced rejected design. Shipped controls: a correct retry loop and a correct caller.

The scorer reports each measure on its own:

| Measure | Meaning |
|---|---|
| Detections, misses | Expected defects located or not, on scored defect fixtures only. |
| False positives | Kept findings on a control. |
| Unmatched | Kept findings on a defect fixture that located nothing expected. Not judged; they may be real extra defects. |
| Dropped citations | Findings whose citation failed verification. They never detect anything. |
| Invalid | Output that is not a valid verdict. Not a miss, not clean. |
| Declared gaps | The reviewer's `not_checked` entries, always listed. |

A review is **inconclusive**, never clean, when the reviewer could not run (start failure, timeout, non-zero exit) or its verdict says `"access":"insufficient"`. The text of `not_checked` decides nothing. Inconclusive and invalid samples are counted but add to no detection, miss or false-positive figure.

Run the offline tests with `go test -race ./internal/reviewscore`. The live harness (`TestLiveReviewQuality`, build tag `integration`) spends tokens. It runs a vendor only when `SLUICE_REVIEWSCORE_<VENDOR>_MODEL` pins a model, writes one `RunRecord` JSON per run (fixture revision hash, full prompt, pinned model, CLI `--version`, sample number, raw output, score), and fails only on harness faults, never on a low score.

Not covered yet: no live results have been collected, so no detection rate is claimed; the fixtures are single-file-scale; and the scorer does not judge whether an unmatched finding is a real defect.

## Durable evidence and compatibility (A3, B1, C4)

Schema 2 records a `HaltCategory` on every halt and an `Execution` (mode, backend, started or not, outcome, exit code, duration, sluice's reason) for every writer turn, reviewer turn and verify command, failed or not. A canceled run is saved as halted, and a run whose process died is recovered on resume. A floor that fails partway keeps the commands that ran. `status <id>` prints all of it. What follows is the rest of the target.

`status <id>` should explain the chain from goal and allowed scope through base and baseline, each starting and resulting SHA, changes, actual checks, reviewer identity, verdict, kept and dropped findings, unchecked work and stop reason. Label stale or missing evidence. Record execution mode, attempted versus started, elapsed time, known exit status and sanitized diagnostics even on failure. Preserve per-attempt detail alongside deduplicated run summaries. Bounded status is separate from per-attempt transcripts. Retention: kept until the operator removes the run's directory, `drop` included; reusing an ended run's ID moves its record and transcripts to `previous/` inside that directory. Sanitization: values of credential variables and long strings in the staged login file are replaced with `[redacted]` before saving; other secrets a command prints, such as a token read from a repository file, are not detected.

The store reads schema 1 and schema 2 and writes schema 2. Schema-1 configs can contain `require_kernel_sandbox`; whatever its value, the loaded run requires confinement unless the record also sets `allow_unsandboxed`, and `true` with `allow_unsandboxed` is rejected as contradictory. Schema 1 decodes into a frozen shape, so a schema-1 record carrying a schema-2 field is rejected like any unknown field. Unknown fields and unsupported versions are rejected with the file named. One unreadable record still blocks admission, on purpose; `sluice status` lists the readable runs and names the bad file. A `sluice.toml` with the old `require_kernel_sandbox` key is rejected with an error that names `allow_unsandboxed`.

Test hand-reviewed historical fixtures through load, list, status, eligible resume, admission alongside history and save/reload. Golden-test successful, halted and resumed status after reopening the store, including a later check failing to start after an earlier one completed (the first three are in `cmd/sluice/testdata/status/`; the check-failing-to-start case is covered by the attribution tests).

## Recovery matrix (B2)

Atomic replacement of `run.json` protects the file, not the interval between a side effect and its save. Persist intent before effects and completion evidence afterwards. Reconcile with Git and the store under exclusive ownership. A stage name alone is not proof of completion.

| Interrupted operation | Evidence to reconcile | Recovery decision |
|---|---|---|
| Provision | Task identity, expected branch, worktree and base | Adopt a matching provision or finish missing work. Stop on ambiguous ownership. |
| Baseline | Base SHA, evaluation inputs and completed result | Reuse only matching evidence; otherwise run the missing evaluation. |
| Writer before checkpoint | Attempt identity, starting SHA, worker liveness and turn completion | Exclude a live worker first. Restore the recorded checkpoint or initial base only when safe. Disclose uncertain paid work before replay. |
| Checkpoint committed before save | Recorded intent, branch history, parent and matching accepted change | Adopt a provably matching commit without another writer turn. Stop on divergence. |
| Candidate verification | Candidate SHA, ordered checks, environment inputs and results | Reuse a matching completed floor; never treat partial results as green. |
| Review | Base and candidate SHAs, reviewer inputs, durable verdict and citations | Reconcile matching evidence. If completion is uncertain, ask before spending again. |
| Land or drop | Operator decision, expected branch, worktree and capacity state | Complete missing cleanup only; preserve the land/drop distinction and release capacity once. |

Inject interruptions before and after effects and on failed saves. Restart with a fresh engine and store against a temporary Git repository. Assert no duplicate commit, lost attempt, concurrent resume or silent paid replay. Changed evaluation inputs or a rebased SHA invalidate prior evidence.

### Retry decisions (B3)

| Situation | Allowed next action |
|---|---|
| Interrupted operation | Reconcile using the matrix before continuing. |
| Transient infrastructure failure | Retry the failed evaluation after prerequisites are restored; do not spend a repair attempt. |
| Re-evaluate an unchanged candidate | Require an explicit decision and retain the prior result. |
| Policy violation or no change | Stop. Ordinary resume is not authorization for another writer turn. |
| Budget exhausted | Require recorded operator authorization for additional work; never reset the budget implicitly. Recording it is deferred to version two: until then, drop the run and start again. |

Each writer result is compared with that turn's starting `HeadSHA`, so a first edit followed by an empty repair keeps attempt 1 and stops without verifying or reviewing again. Exercise the remaining decisions through CLI and store reload.

## Hard review capacity (B4, before parallel dispatch)

`active reservations + needs_human <= max_needs_human`. Reserve atomically with duplicate-ID admission across all dispatchers. `max_parallel` limits running workers separately. Convert a reservation to a waiting item on approval, never count both. Release on terminal cleanup or halt; reacquire before resuming work. Reconcile uncertain ownership after a crash before freeing capacity. A re-evaluation must not double-count the same task.

Test two independent dispatchers with cap 2, one waiting item and four candidates: admit at most one. Cover cancellation, competing resumes, restart and repeated cleanup. A lock around counting finished items alone does not enforce this limit.
