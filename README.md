# sluice

Vendor-neutral coding-agent orchestrator in Go, mid-build: the worktree state machine, `FileMask` enforcement, process-group `verify` runner, citation check, and CLI lifecycle work offline against `vendor = "fake"`, while live vendor CLI adapters and OS sandboxing are still unwired.

`sluice` owns `git`; agents edit files inside a `FileMask` and never commit, switch branches, or merge.

## Try what works today

`testdata/demo/init-playground.sh` builds `./bin/sluice` and creates a scratch Go repository at `/tmp/sluice-playground/repo` wired to `testdata/demo/fake-agent.sh` and `verify = [["go", "test", "./..."]]`:

```sh
./testdata/demo/init-playground.sh

# 1. Bounded repair loop (attempt 1 fails `go test`, attempt 2 repairs, citation check drops 1 hallucinated line)
./bin/sluice run -repo /tmp/sluice-playground/repo -task /tmp/sluice-playground/tasks/fix-add.toml
./bin/sluice status fix-add -repo /tmp/sluice-playground/repo
./bin/sluice land fix-add -repo /tmp/sluice-playground/repo

# 2. FileMask veto (writer touches `.github/ci.yml` -> worktree wiped, exits 1)
./bin/sluice run -repo /tmp/sluice-playground/repo -task /tmp/sluice-playground/tasks/rogue-ci.toml

# 3. Fail-closed reviewer (non-JSON output exits 2) + checkpoint resume from `reviewing` (exits 0)
./bin/sluice run -repo /tmp/sluice-playground/repo -task /tmp/sluice-playground/tasks/flaky-review.toml
./bin/sluice resume flaky-review -repo /tmp/sluice-playground/repo
./bin/sluice status -repo /tmp/sluice-playground/repo
```

Run the test suite offline:

```sh
go test -race ./... && go vet ./...
```

## CLI

| Command | What it does | Refuses when |
|---|---|---|
| `sluice run -task <task.toml> [-config <sluice.toml>] [-repo <dir>]` | Provisions `<git-common-dir>/sluice/worktrees/<id>` on `sluice/<id>`, runs write → verify → review up to `max_attempts` (default `2`) | `needs_human` runs hit `max_needs_human` (default `2`), model is unpinned (`*-latest`), or writer and reviewer share a vendor without `allow_same_vendor = true` |
| `sluice status [<id>] [-repo <dir>]` | Lists persisted runs from `<git-common-dir>/sluice/runs/<id>/run.json`, or prints per-attempt commits, verify status, kept/dropped citations, and `Not checked` items | `<id>` does not exist |
| `sluice resume <id> [-repo <dir>]` | Resumes a `halted` run from its persisted `LastStage` (`queued`, `writing`, `verifying`, or `reviewing`) | Run is not in `halted` |
| `sluice land <id> [-repo <dir>]` | Marks a `needs_human` run `landed`, deletes the scratch worktree, and leaves branch `sluice/<id>` intact to merge | Run is not in `needs_human` |
| `sluice drop <id> [-repo <dir>]` | Marks a run `dropped`, freeing its backpressure slot and deleting both the scratch worktree and branch `sluice/<id>` | Run is already `landed` or `dropped` |
| `sluice help [<command>]` | Prints top-level or per-command flags and exit codes | Unknown `<command>` |

Exit codes: `0` (`needs_human` reached, or `status`/`land`/`drop`/`help` succeeded), `1` (verify/review exhausted `max_attempts`, empty writer diff, or `FileMask` violation), `2` (usage/TOML error, backpressure full, unpinned model, or reviewer/CLI infrastructure failure).

## Staged Roadmap (not wired yet)

- **Close `v0.1` (single hardened worker cell):**
  - Live `claude`, `codex`, and `gemini` subprocess runners in `internal/agent` (`NewRouter` currently registers `"fake"` only) plus persisted per-attempt agent logs.
  - Cross-vendor environment scrubbing stripping non-active vendor API keys and `SSH_AUTH_SOCK`.
  - OS kernel sandboxing (`sandbox-exec` on macOS, `bwrap` on Linux) in `internal/workspace` enforcing read-only review and `protected_paths` (`.git/**`, `.github/**`, `sluice.toml`) during execution.
  - AST/import conformance checks in `internal/architecture`.
- **`v0.2` (deterministic wave runner & sibling rebase bus):** `plan.toml` ordered `[[waves]]` of `Task`s, pre-flight disjoint-`FileMask` validation across parallel siblings, `flock`-guarded `RunStore` admission, a `WaitGroup.Go` worker pool, inline `sluice run` task flags, and automatic sibling rebase + 0-token `verify` re-runs on `land`.
- **`v0.3` (`sluice plan` spec & decomposer):** read-only Architect turn (`ReviewerMask()`) that inspects the repository, drafts a short spec and `plan.toml` wave manifest, and pauses at a human approval checkpoint before `v0.2` dispatches workers.
- **Additional concurrency axes:** multi-vendor concurrent review quorums over clean checkpoint commits and `TestOnlyMask` → `ImplOnlyMask` split test/code passes.

## Docs

- [docs/overview.md](docs/overview.md) — five-stage loop overview
- [docs/design.md](docs/design.md) — state machine, config schema, package boundaries, `v0.1`–`v0.3` roadmap, and rejected approaches
- [docs/diagrams/sluice-roadmap-and-ux.md](docs/diagrams/sluice-roadmap-and-ux.md) — developer-perspective workflow, two-wave terminal sequence, and parallelization diagrams
- [docs/diagrams/sluice-c4.md](docs/diagrams/sluice-c4.md) & [docs/diagrams/sluice-operations.md](docs/diagrams/sluice-operations.md) — C4 package boundaries, state machine, and turn sequences
- [docs/prior-art.md](docs/prior-art.md) — mechanisms and anti-patterns taken from five external harnesses
- [AGENTS.md](AGENTS.md) — operating contract and Go house rules
