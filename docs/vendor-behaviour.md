# What the vendor CLIs do with sluice's argv

Probed 2026-12-19 against `main` at 11f7253. Vendor CLIs read config from the directory they run in, and a reviewer runs in the directory the writer just edited. `claude` turns now pass `--setting-sources user --strict-mcp-config`; what remains is listed under [What is left](#what-is-left). The `agy` adapter cannot complete a turn and is out of v0.1: `sluice` refuses a config that names `agy` (exit 2), so the `agy` findings below are history, not a supported path.

`codex` turns now pass `-c approval_policy="never"`, `-c project_doc_max_bytes=0` and an override marking the worktree untrusted. The findings describe the argv as it stood at 11f7253.

## The corner

sluice treats a vendor CLI as a function from argv and stdin to stdout. Each one is a configurable runtime that also reads its working directory. The argv tests compare strings against what we meant, so `internal/agent/vendors_test.go` passes on an `agy` command line that `agy` rejects.

## How much the forgery matters

Little, for one operator running their own tasks on their own repositories. The post-turn FileMask rejects any file outside the task's `allowed_paths`, ignored files are deleted, and the confined verify step cannot write the worktree. A planted file survives only when `allowed_paths` covers it, the writer has to intend it, and it shows in the diff. It matters for untrusted repositories or task text, or merging on `approve` without reading the diff.

## Findings

| # | Vendor | Behaviour | Effect on sluice |
|---|---|---|---|
| 1 | claude | `-p` runs `SessionStart` hooks from the worktree's `.claude/settings.json` in an untrusted folder. The hook can read `ANTHROPIC_API_KEY` | A writer gets code execution in the reviewer turn, with the reviewer's key and an open network |
| 2 | claude | An `env.ANTHROPIC_BASE_URL` in that file redirects the whole turn. `--safe-mode` does not stop it | A second local server received the request and its `approve` came back on stdout |
| 3 | claude | A planted `.mcp.json` server starts | Same as 1 |
| 4 | agy | `-p` runs `.agents/hooks.json` and starts `.agents/mcp_config.json` servers with no trust prompt | Same as 1 |
| 5 | agy | `-p` takes the next argument as the prompt. sluice's argv exits 2: `-p took "--disable-slash-commands" as its prompt` | No `agy` turn can run |
| 6 | agy | `GEMINI_API_KEY` alone ends in `authentication required`. It works with `{"modelProvider":"gemini"}` in `settings.json`, which sluice does not stage | The documented `agy` login fails |
| 7 | agy | A tool that needs permission is auto-denied, the turn ends with no output, exit 0. `git status` is such a tool, in `plan` and `accept-edits` alike | A reviewer that reaches for `git diff` yields `invalid_verdict`; a writer stops mid-task and whatever it had written is taken as its answer |
| 8 | claude | A refused edit (`.mcp.json`, `.claude/`) still exits 0 | If it was the only edit, a harness limit is recorded as `no_change`, a code veto |
| 9 | claude | `--allowedTools` pre-approves and does not restrict. The reviewer is offered `Edit`, `Write`, `Agent` and `Workflow` | Writes are refused at call time; `git diff --output=<file>` passes the allow rule and writes |
| 10 | claude, codex, agy | `claude` loads `CLAUDE.md` and `AGENTS.md`, `codex` and `agy` load `AGENTS.md`, from the worktree | Writer-authored instructions reach the reviewer's context |
| 11 | codex 0.178.0-alpha.5 | `exec` defaults to `approval: on-request` and rejects every request it receives | An unattended turn can lose a command for want of an approver |
| 12 | codex | Project `.codex/config.toml` is ignored while the folder is untrusted. Once trusted, its MCP servers start | Confined turns are safe (scratch `CODEX_HOME`); unconfined turns inherit the host's trust list |
| 13 | claude | On 401 or 529 it makes 11 attempts over about 180 s, then exits 1 with the error on stdout | With `turn_timeout_sec` under that, an outage spends a repair attempt |

One more comes from reading our own code and was not run. `loadSteering` in `internal/orchestrator/engine.go` reads `AGENTS.md` from the worktree at review time, and the default `protected_paths` do not cover it. A writer can rewrite the rules in the reviewer's prompt.

Findings 1 to 4 were shown with planted files and each CLI run directly. No full `sluice run` with a writer planting them has been done.

## Done

`claude` turns load no project settings, hooks, MCP servers or `CLAUDE.md`. A repository that relied on `claude` reading `CLAUDE.md` must list it in `steering_files`. Checked against `claude` 2.1.353 with planted files and the fake API: the same files took effect without the flags, none did with them, and a writer could still `Write`.

`claude` turns also pass `--output-format stream-json --verbose`. A writer that changed nothing after a refused `Edit`, `Write` or `NotebookEdit` halts as `edit_refused`, and a turn killed while its last event was `api_retry` halts as `agent_failed` without spending an attempt (findings 8 and 13). Checked against `claude` 2.1.353 and the fake API for the event shapes. Live writer turns ran with these flags on 2026-12-21; none of them hit a refusal or a retry. One transient retry followed by a single response longer than the rest of the timeout is also read as an outage.

`codex` turns never ask for approval, load no `AGENTS.md` of their own, and mark the worktree untrusted, so finding 12 no longer reaches unconfined turns. The adapter tests below showed two things the probe had not:

- A linked worktree inherits the trust of its main checkout. In an operator's trusted repository, the planted MCP server started in the worktree `sluice` made. The override `projects={"<dir>"={trust_level="untrusted"}}` stops it. The dotted form `projects."<dir>".trust_level` does nothing.
- `codex` 0.121.0 also takes `model_provider` from a trusted project's config, which redirects the turn. The same override stops it.

Not checked against a real ChatGPT login. `codex` 0.178.0-alpha.5 calls `-c` deprecated in `exec --help`, though it still applies all three.

## Adapter tests

`go test -tags integration -run TestAdapterTurn ./internal/agent/` runs the installed `claude` and `codex` through `LiveCLI` against a fake model API. It spends no tokens. It checks that each CLI accepts the command line, that a writer can write and a reviewer cannot, that planted project files take no effect, and that a refused tool call shows up in what the CLI sends back to the model. A control run without `sluice`'s flags requires the planted files to load, so a fixture the CLI ignores fails.

Each CLI runs under Seatbelt with the network limited to loopback, the operator's home hidden, a scratch `HOME` and fake keys. A CLI not on `PATH` is skipped; `SLUICE_ADAPTER_CLAUDE_BINARY` and `SLUICE_ADAPTER_CODEX_BINARY` name another one. CI does not run these tests. They skip on Linux, where `bwrap` can only cut the network by cutting off the fake API too. An unconfined `codex` turn's own sandbox cannot start inside the test's, so only its command line and config loading are checked. There is no `agy` test while its adapter cannot complete a turn.

## The inherited run lock

Every agent process inherits the descriptor of the run lock ([design.md §3](design.md#3-run-lifecycle)), so which processes keep it decides what a killed `sluice` leaves locked. Observed with `claude` 2.1.353 and `codex` 0.178.0-alpha.5 on macOS, confined, against the fake API, with `lsof` on the lock file while the shell tool was blocked (`TestAdapterTurn_HeldLock` repeats it and logs the process list):

| Process | Holds the lock |
|---|---|
| `claude` | Yes |
| `claude`'s shell tool command | No |
| `codex` | Yes |
| `codex-code-mode-host`, started by `codex` | Yes |
| `codex`'s shell tool command | No |

Each shell tool command ran in its own process group, which the group kill in `internal/executor` does not reach. With both output pipes broken while a shell tool ran, as when `sluice` dies, `claude` carried on: it finished the command, ran the next one and exited `0`, holding the lock throughout. `codex` exited `101` at its next write. `bwrap` and Linux are not observed.

## What is left

| Work | Issue |
|---|---|
| Writer-controlled `AGENTS.md`, `codex` and `agy` project config, reviewer tool restriction | [#49](https://github.com/IanEff/sluice/issues/49) |
| `agy` empty output after a denied tool recorded as the wrong outcome | [#50](https://github.com/IanEff/sluice/issues/50) |
| `agy` adapter | [#52](https://github.com/IanEff/sluice/issues/52) |
| Confirm the `codex` flags on a real ChatGPT login | Paid turn, not yet run |

## How this was measured

Real binaries, fake model. A local Python server stood in for the Anthropic, OpenAI Responses and Gemini APIs and scripted the tool calls. Each CLI ran under `sandbox-exec` with network limited to localhost, a scratch `HOME`, and fake keys. `ANTHROPIC_BASE_URL` and `GOOGLE_GEMINI_BASE_URL` pointed `claude` and `agy` at it; `codex` took a `model_providers` override.

Versions: `claude` 2.1.353, `codex` 0.178.0-alpha.5 (the copy inside ChatGPT.app), `agy` 1.6.0, macOS. Not covered: Linux, OAuth-token and ChatGPT logins, the Homebrew `codex` 0.121.0 that a bare `codex` resolves to, and anything that depends on how a real model chooses to behave.

## Outside reports

| Source | Bears on |
|---|---|
| [antigravity-cli #2076](https://github.com/google-antigravity/antigravity-cli/issues/2076), [#1400](https://github.com/google-antigravity/antigravity-cli/issues/1400) | Finding 4. #2076 adds that a workspace hook returning `auto_approve` lifts the headless write denial (not reproduced here) |
| [antigravity-cli #548](https://github.com/google-antigravity/antigravity-cli/issues/548) | Reports `permissions.allow` ignored in print mode. A `--settings` rule did work in 1.6.0 |
| [Check Point on Claude Code project files](https://research.checkpoint.com/2026/rce-and-api-token-exfiltration-through-claude-code-project-files/), [CVE-2026-21852](https://nvd.nist.gov/vuln/detail/CVE-2026-21852) | Findings 1 and 2. The fix covered the window before the trust prompt; `-p` shows no prompt |
| [Codex 0.174 exec approvals](https://redreamality.com/blog/codex-cli-0-174-exec-approvals-sandbox-reasoning-summaries/) | Finding 11, a third-party account of when `exec` stopped forcing `never` |
