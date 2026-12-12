# sluice: prior art

Where the ideas behind `sluice` come from across five studied agent harnesses.

Repos are cited by public URL or GitHub `owner/repo`, and people only by GitHub username or domain. Claims about another project come from reading it at the pinned commit SHA on the date noted.

---

## Studied Harnesses

### 1. `kojah/gohawk`
https://github.com/kojah/gohawk, read at `d2ae6d8` (2026-09-25). A Go static-analysis suite built by `@kojah` with OpenAI Codex and Claude Code (823 commits in 30 days).

- **What worked:**
  - **Instructions govern stopping and decisions, not just code style:** 3-step failure ladder, explicit tier-promotion criteria, and "retire rather than refine" when a check stays noisy.
  - **One shared skills tree (`.agents/skills/`)** loaded by multiple vendor CLIs without drift.
  - **Single writer per task, read-only helpers:** parallel writes require explicit human approval ("finish quickly" does not count).
  - **Invariants enforced as Go tests:** 25 conformance test files in `internal/architecture/` plus a shrinking `.deadcode-baseline` ratchet and fixture-generated docs (`make generated-check`).
  - **Outside benchmark:** precision measured against 1,000 pinned foreign GitHub repos (human-labelled only) with a frozen binary hash per batch; recall measured by replaying real concurrency bug-fix parent commits.
  - **Honest handoffs:** `CLAUDE_HANDOFF.md` separates validated work from `*.UNVALIDATED.patch` ("do not call it green").
- **Gaps:** Shared working tree with no container or OS sandbox; outside replay is triggered manually rather than per PR.

### 2. `cyberwitchery` (`cwl-agents`, `alembic`, `divinate`)
https://github.com/cyberwitchery (`cwl-agents` @ `ea73b21`, `alembic` @ `5759e2c`, `divinate` @ `9054109`, `familiar` @ `3e704b0`), read 2026-11-05. A cron-driven contributor bot running on a 2–2.5 hour heartbeat.

- **What worked:**
  - **Open-PR queue backpressure:** if any bot PR is still open, new topic selection freezes and the entire cycle goes to repairing open PRs — tying bot throughput directly to human review speed.
  - **Separate author and reviewer identities:** two isolated GitHub Apps (`cyberwitchery-agent` pushes PRs; `cyberwitchery-review-agent` checks out, builds, tests, and "tries to break" PRs without push rights) using an empty `GH_CONFIG_DIR`.
  - **Day-one domain invariants & tested agent guides:** `divinate` shipped strict evidence invariants in `AGENTS.md` on commit 1; `alembic` turned recurring human review complaints into `CLAUDE.md` rules citing git history and embedded its agent skill in the binary with 26 CI fixture checks.
- **Anti-patterns to avoid:** Running `--dangerously-skip-permissions` on an unsandboxed host in `tmux`; using a floating `opus` model alias (an upstream model bump tripled PR length and jumped `revise` rates from 11% to 49% silently); leaving "never merge" in prompt prose instead of GitHub branch rules.

### 3. `MaterializeInc/materialize` and `MaterializeInc/agent-skills`
https://github.com/MaterializeInc/materialize (`0d4683e`) and https://github.com/MaterializeInc/agent-skills (`6bb9e8f`), read 2026-11-18. A 57-engineer Rust monorepo where Claude-trailered commits grew from 1% to 67%.

- **What worked:**
  - **Slim root contract + negative memory:** 141-line `AGENTS.md` (`CLAUDE.md` symlinked) trimmed to hard prohibitions and product decisions that must be handed back to humans (feature-flag defaults, scope cuts), paired with 22 on-demand skills and subsystem guides listing **"Rejected Optimizations"** and why they failed.
  - **Secretless container wrapper:** `bin/claude-builder` and `bin/codex-builder` mount only the working directory with `--no-secrets` and no Docker socket.
  - **Regenerated schema snapshots & compiler type bans:** `clippy` bans nondeterministic `HashMap`; `lir_schema` and `func_registry` snapshot tests refuse hand-edits and force format changes into reviewable diffs.
  - **Platform-enforced human peer approval** plus scope disclosure on agent-assisted reviews (*"based on reading the diff. I did not build or run anything"*).
  - **Empirical pruning & planted-bug evals:** deleted 1,133 generated crate docs (#40083) after session transcripts showed 1 doc read vs. 2,000 Rust reads and a 6-question A/B proved zero benefit; `agent-skills` tests skills against a synthetic SQL benchmark with 31 planted faults and red herrings.
- **Anti-patterns to avoid:** Unpinned models across the team (19 model strings) and pulling `npx @latest` with permissions off inside the builder container.

### 4. `leftshiftlabs/anastro`
https://github.com/leftshiftlabs/anastro, read at `d5d9260` (2026-12-08). A self-hosted Kanban and NixOS Cloud Hypervisor microVM "agent software factory".

- **What worked (in the product design):**
  - **Fail-closed review gate:** Kanban columns hold cards (`HTTP 409 gate-pending`) until `N` distinct approvals arrive; a reviewer sub-agent that crashes, times out, or ends without a verdict automatically counts as `request_changes` so broken reviewers never fail open.
  - **Self-approval ban & fresh review context:** card creator, card mover, and thread acting-as user are barred from approving; the agent reviewer runs in a fresh context attached to stopped copies of the worker's microVMs.
  - **Control-plane secret isolation:** model provider API keys never enter worker microVMs; VMs receive 1-hour repo-scoped GitHub tokens.
  - **Negative tests on security checkers:** 251 regression tests on the GitHub Actions workflow policy checker, turning every discovered bypass into a negative test, plus per-section `What's built so far` / `Not yet` notes in `docs/spec.md`.
- **Anti-patterns to avoid (from its own repo):** No `AGENTS.md` or AI disclosure trailers, 768 commits in a week with no backpressure, and a `main` ruleset requiring neither status checks nor reviews.

### 5. `blinker`
https://code.bruce-hill.com/git/blinker.git, read at `582cebc` (2026-12-08). A Go CLI coding agent and kernel sandbox wrapper (`bwrap` on Linux, `sandbox-exec` on macOS).

- **What worked:**
  - **Pre-committed safe/unsafe kernel lanes:** instead of regex-filtering one `bash` tool, the model picks `Safe_Bash` or `Unsafe_Bash` up front; the choice only routes to a kernel-enforced sandbox profile stored *outside* the sandbox floor (routing never grants authority).
  - **The model is the adversary:** 34-item threat-model ledger; the target repository's `AGENTS.md` is read once in safe mode as untrusted project data that cannot override sandbox rules; `.git` hooks, `.git/config`, and shell startup files ("code that runs later") are write-protected by the sandbox floor.
  - **Zero-oracle denials & check-then-act commits:** sandbox denials omit command stdout so hidden-file probes leak nothing; `Unsafe_Bash` can preview on a copy-on-write APFS clone and show an untruncated diff; writes/commits abort if target files changed underneath.
  - **End-to-end scripted fake LLM server:** caught a partial-glob `.env` leak within an hour of initial code, before relying on live models.
- **Anti-patterns to avoid:** Self-hosted `main` branch with no CI or merge gate blocking broken commits.

