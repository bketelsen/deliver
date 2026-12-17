# Project Name

<!-- One paragraph: what this project is and who it serves. Point at
docs/README.md as the entry point for everything else. Keep this file under
~200 lines — it is loaded into every agent session; long files dilute the
rules that matter. -->

One or two sentences describing the project. Start at
[docs/README.md](docs/README.md).

This file (`AGENTS.md`) is the CANONICAL agent instructions — `CLAUDE.md`,
`GEMINI.md`, `.cursorrules`, and `.github/copilot-instructions.md` are symlinks
to it, and `.claude/skills` symlinks to `.agents/skills/`
([ADR-0002](docs/adr/0002-agent-portable-instruction-surface.md)). Edit only
the canonical paths; keep content tool-agnostic.

## Skills (follow these for common tasks)

Step-by-step procedures live in [.agents/skills/](.agents/skills/); follow
them rather than improvising, whichever agent you are:

<!-- One bullet per skill: **When to use it** → [.agents/skills/<name>/SKILL.md].
Add a skill whenever you find yourself re-explaining a multi-step procedure.
Start from a copy of .agents/skills/SKILL.template.md. -->

- *(none yet — add the first one when a procedure repeats)*

## Code conventions (live — the code exists)

<!-- The most important section. Rules here must describe the code AS IT IS,
not aspirations — an agent that follows a stale rule produces broken work.
Graduate a rule into this list only when the code enforcing or exemplifying
it has landed; until then it lives in a design doc as intent.

Write rules imperatively and concretely, each with enough mechanism to be
followed without asking ("Storage only via db.Open(slug, migrations)" — not
"use the database layer"). Point at one canonical example in the code for
every structural rule. Rules that remove a degree of freedom are the
valuable ones: every choice an agent doesn't have to make is a failure mode
removed. -->

- *(add rules as the code that enforces them lands)*
- Run `make verify` before you call any change done. CI job `verify` runs
  `make ci`, which also checks the corrections records against the PR base: no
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
clock). No network and no wall clock in unit tests (inject them). A flaky test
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
The template gate runs the README checker unchanged for root `README.md`
([core README spec](https://github.com/frostyard/core/blob/main/docs/specs/readme.md),
baseline B17, rules R1 to R12).

## Repository boundary

<!-- A new project: replace this section with what does NOT belong in your
repo (secrets, personal data, generated files that are actually build
outputs, apps that belong elsewhere). -->

- This repository holds the starting files of a new repository and the gate
  that checks them. It holds no application code, no secrets, no build outputs
  and no project-specific content: those belong in the repository created from
  it.
- An org-wide rule is decided in frostyard/core (an ADR listed in
  `docs/org-adrs.md`); this repository only follows it. Change the 3 vendored
  core files only by copying them again from core (see **Vendored files**).

## Releases and dependencies

<!-- A new project: replace this section with its tag format, how a release
starts, who tags, the version rule and its internal dependencies. -->

- Tag format: none. This repository has no tags and no releases.
- How a release starts: no release. A new repository copies `main` when it is
  created from the template; a merge to `main` reaches only repositories
  created after it, never an existing one.
- Who tags: nobody. Agents never tag, push tags or create a release.
- Version rule: none.
- Internal dependencies (Dependabot bumps the action SHAs monthly; change a
  `mise.toml` or `mise.lock` pin with `mise lock`):
  - frostyard/core's reusable workflow `pr-triage.yml`, pinned in
    [`risk-paths.yml`](.github/workflows/risk-paths.yml).
  - The 3 vendored core files (see **Vendored files**), each pinned by core
    commit and sha256 in `checkVendored()` of
    [`scripts/check-template.mjs`](scripts/check-template.mjs).
- Who uses this repository: every repository created with **Use this
  template**. Each holds a copy, not a link.

## Documentation rules

`make verify` checks only 2 of these: each doc is in the `docs/README.md`
index (and its links resolve), and each ADR that a design doc links links that
design doc back. Check the rest yourself.

Docs live in `docs/` in four categories. **Every new doc starts from its
category's `TEMPLATE.md`** and follows its structure:

- `docs/adr/` — why we decided. Immutable once Accepted; reversals are new
  ADRs that mark the old one Superseded. This includes ADRs 0001 to 0003 that
  come with the template: their `YYYY-MM-DD` date is a placeholder, not a
  draft status. A new org-wide rule goes in a core ADR listed in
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
