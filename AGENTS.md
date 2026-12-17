# deliver

deliver turns a spec into a checked and reviewed pull request. It runs one fixed
pipeline with Claude, Codex and scripts, for an orchestrating agent or a person.
Start at [docs/README.md](docs/README.md).

This file (`AGENTS.md`) is the CANONICAL agent instructions — `CLAUDE.md`,
`GEMINI.md`, `.cursorrules`, and `.github/copilot-instructions.md` are symlinks
to it, and `.claude/skills` symlinks to `.agents/skills/`
([ADR-0002](docs/adr/0002-agent-portable-instruction-surface.md)). Edit only
the canonical paths; keep content tool-agnostic.

## Skills (follow these for common tasks)

Step-by-step procedures live in [.agents/skills/](.agents/skills/); follow
them rather than improvising, whichever agent you are:

- **Drive `deliver` as an orchestrator** →
  [.agents/skills/drive-deliver/SKILL.md](.agents/skills/drive-deliver/SKILL.md).
  It is made for agents that work outside this repository, so it must stand
  alone: full URLs, no relative links.

Start a new skill from a copy of `.agents/skills/SKILL.template.md`.

## Code conventions (live — the code exists)

**Layout.**

| Path | What it is |
| --- | --- |
| `cmd/deliver/` | Options in, JSON out. No logic |
| `internal/engine/` | Runs, outcomes, workspace, supervisor ([design](docs/design/run-engine.md)) |
| `pipeline/*.yaml`, `pipeline/prompts/` | The runbooks and the prompts ([design](docs/design/delivery-pipeline.md)) |
| `pipeline/scripts/` | The gates, and every contact with GitHub |
| `systemd/` | The daily timer for `prune` ([guide](docs/guide.md#remove-old-workspaces)) |
| `runs/`, `bin/` | Output, not in git |

**Gates.**

- A gate is a script that records the commit it accepted. Never let a model, a
  prompt or a caller decide whether a gate passed
  ([ADR-0006](docs/adr/0006-bind-every-gate-to-one-commit.md)).
- `publish.sh` is the only script that pushes, and only a commit that equals
  `gates/verified` and `gates/reviewed`.
- Start every agent and every check of a target repository through
  `no-credentials.sh`
  ([ADR-0007](docs/adr/0007-keep-credentials-from-agents-and-sandbox-the-reviewer.md)).
- A script ends a failed step with `stop <outcome> "<message>"` from `lib.sh`.
  The message goes to an agent or to the caller, so say what to do.
- A script that changes something on GitHub must be safe to run twice.

**Engine.**

- Go standard library only. A new dependency needs an ADR.
- The run folder is the only state. Change its files with `writeJSON`, and only
  while you hold the lock ([spec](docs/specs/run-folder.md)).
- A new outcome needs: the constant and its row in `outcomes` (`status.go`), a
  row in the [command line spec](docs/specs/cli.md#outcomes) and in the skill,
  and a test.
- Refuse a request with `refuse(code, …)`. Codes are stable; add each new one to
  the [spec](docs/specs/cli.md#errors).

**Keep the skill current.** Calling agents know `deliver` only from the
[`drive-deliver` skill](.agents/skills/drive-deliver/SKILL.md).

- A change to a command, an option, a default, a status field, an outcome, an
  error code or a limit updates the skill and the
  [command line spec](docs/specs/cli.md) in the same PR. So does a change to
  what a caller should do next.
- Read the whole skill against the change, not only the line that names it. If
  nothing in it must change, say so in the PR.
- `TestDocumentsNameEveryOutcome` guards only the list of outcomes. The rest is
  yours to check.

**Tests.**

- A change to a gate, a script or an outcome needs a scenario that fails without
  it ([ADR-0011](docs/adr/0011-test-the-pipeline-with-fake-agents-in-the-gate.md)).
  `TestGates` in `internal/engine/engine_test.go` is the example. Teach
  `testdata/fake-agent.mjs` or `testdata/fake-gh.mjs` the behavior.
- When real GitHub differs from `fake-gh.mjs`, change the fake first and see the
  test fail.
- Never run a test against a real GitHub repository.

**Upgrades.** After a change in `pipeline/package.json`, also run
`make sandbox`. It uses a few tokens and needs a Codex login. If it fails, the
reviewer can leave its sandbox: do not merge.

**Gate of this repository.**

- Run `make ci` before a push. CI job `verify` runs the same command. It covers
  the structure of the repository, lint, the build and the tests, and it checks the corrections records against the PR base: no
  record removed or renamed, only an empty `promoted_to` filled, and the old
  corrections file does not come back. Run `make ci BASE=origin/main` for the
  same check locally.
- A doc that says what a gate refuses names the command, the condition it
  runs under (for example `make ci BASE=<ref>`, not `make ci`) and each change
  the gate allows (for example a filled empty `promoted_to`), as the
  `Makefile`, the workflow and the gate's code define them.
- `mise.toml` and `mise.lock` pin every tool the gate runs (ADR-0043 in core);
  run `mise install` to get those versions. Change a pin only with `mise lock`,
  in a commit of its own.
- Changelog fragments are an opt-in add-on: see
  [addons/changelog/README.md](addons/changelog/README.md). Once installed,
  `changelog.d/README.md` holds its rules.

**Test reliability.** No sleeps for timing (wait on a condition or inject a
clock). No network and no wall clock in unit tests (inject them). The engine
tests start real processes: wait for a condition with `waitFor`. A flaky test
gets an issue, then a fix or a quarantine (skip with the issue link) in the
same PR. Never retry a job or a test until it is green.

**Blocker to guard.** When a review (agent cross-review, owner review, or a
human) finds a blocking point, the PR that fixes it also adds a guard: a
targeted test that fails without the fix (preferred), or an `AGENTS.md` rule
when no test can catch it. The same PR adds 1 record file under
`.memory/corrections/` (name `<date>-pr-<N>-<words>.json`; `evidence`: the PR
and the review; `promoted_to`: the test or the rule). See `.memory/README.md`.

**Risk paths.** `.github/risk-paths.json` gives each glob a level, from `L1`
(read every line) to `L4` (title and CI); `L1` and `L2` also add `risk:high`,
which means the high risk tier. Add a path when you add a file of that kind
(signing, auth, publish, secrets, destructive operations, CI), with a `why`
that names its category. The gate requires schema version 2.

**Vendored files.** `scripts/lib/risk-paths.mjs`,
`scripts/lib/check-readme.mjs` and `scripts/check-corrections.mjs` are copies
from frostyard/core; never edit them by hand (`make verify` checks their hashes).
The gate runs the README checker unchanged for root `README.md`
([core README spec](https://github.com/frostyard/core/blob/main/docs/specs/readme.md),
baseline B17, rules R1 to R12).

## Repository boundary

- This repository holds the engine, the pipeline and their documentation. It
  holds no specs of real work, no run folders, no tokens and no private
  repository names. It is public.
- What to build, when, and whether to merge belongs to the caller
  ([ADR-0004](docs/adr/0004-separate-the-delivery-engine-from-the-orchestrator.md)).
- Rules of one target repository belong in that repository, not in a prompt here.
- An org-wide rule is decided in frostyard/core (an ADR listed in
  `docs/org-adrs.md`); this repository only follows it. Change the 3 vendored
  core files only by copying them again from core (see **Vendored files**).

## Releases and dependencies

- Tag format: none yet. There are no tags and no releases; people use a checkout
  of `main`.
- Who tags: nobody. Agents never tag, push tags or create a release.
- The first release needs `.svu.yml` and a `bump` target (see
  [org-wide decisions](docs/org-adrs.md#when-they-apply)).
- Dependencies:
  - acp-runner and the two ACP adapters, exact versions in
    `pipeline/package.json` (see **Upgrades**).
  - Go in `go.mod`, the other tools in `mise.toml`.
  - frostyard/core's reusable workflow `pr-triage.yml`, pinned in
    [`risk-paths.yml`](.github/workflows/risk-paths.yml).
  - The 3 vendored core files (see **Vendored files**), each pinned by core
    commit and sha256 in `checkVendored()` of
    [`scripts/check-template.mjs`](scripts/check-template.mjs).

## Documentation rules

`make verify` checks only 2 of these: each doc is in the `docs/README.md`
index (and its links resolve), and each ADR that a design doc links links that
design doc back. Check the rest yourself.

Docs live in `docs/` in four categories. **Every new doc starts from its
category's `TEMPLATE.md`** and follows its structure:

- `docs/adr/` — why we decided. Immutable once Accepted; reversals are new
  ADRs that mark the old one Superseded. A new org-wide rule goes in a core ADR listed in
  `docs/org-adrs.md`; a new project rule goes in a new ADR.
- `docs/design/` — how it fits together. Living; updated in place to match
  reality. The [product vision](docs/design/vision.md) is the starting document
  for intended users, outcomes and scope. For product discovery, read the
  approved vision and cite the user benefit of a proposed change.
- `docs/specs/` — exact contracts. Change only alongside implementing code.
- `docs/plans/` — order of work. Phases with "Done when" outcomes.

### Cross-linking is mandatory

A doc without its required links is incomplete — do not finish a docs change
until they exist, in both directions:

- **ADR** → links every design doc/spec it shapes, and prior ADRs it builds on.
- **Design doc** → links the ADR(s) providing its rationale, the spec(s)
  pinning its contracts, and the roadmap phase that builds it.
- **Spec** → links its motivating ADR(s) and the design doc showing where it
  fits.
- **Plan** → every phase links the design docs/specs it implements; resolved
  open questions become ADRs.

When you touch a doc, verify its links still hold (targets exist, section
anchors valid) and add the back-links on the targets. Use relative paths.

### Housekeeping

- New doc ⇒ add a line to the index in [docs/README.md](docs/README.md).
- New significant decision ⇒ new ADR *first*, then update the affected design
  docs/specs in the same change.
- Convert relative dates ("next weekend") to absolute dates in all docs.
