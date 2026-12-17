# sluice: overview

`sluice` is a vendor-neutral coding-agent orchestrator written in Go. Its job is to help a person decide whether a change deserves review. A successful run should show what was evaluated and what remains uncertain. A failed run should distinguish code that needs repair from an evaluation that never happened.

## Today

A person supplies a task, repository rules and path scope. `sluice` provisions a Git worktree, steers a writer CLI, checks the resulting changes against `FileMask` and commits accepted edits. Repository checks run before a read-only, repo-aware reviewer from a different vendor by default. Failures feed a bounded repair loop, and three things spend an attempt: a check that ran and failed, a writer or check that ran out of time, and a reviewer `revise` with a verified blocking finding. A command that could not start halts with exit `2`, and `sluice status` says which stage failed and why. `needs_human` means the floor passed and the reviewer approved with no kept blocking findings; the person still decides whether to merge.

The execution boundary and citation checks serve different purposes. The former constrains a process. The latter checks that a finding refers to real source. Neither proves that a reviewer noticed a broken caller or an unmet requirement.

## Before parallel work

Establish a green base before spending writer tokens, keep per-attempt transcripts, and reconcile interrupted work before repeating it. Measure reviewer performance against known defects and clean controls. Reserve human review capacity before dispatching parallel workers.

See the [current design and roadmap](design.md), [evaluation and recovery contract](evaluation.md), and [lessons from other harnesses](prior-art.md).
