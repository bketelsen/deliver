# Documentation

Docs are split by the question they answer:

| Directory | Question | Contents |
| --- | --- | --- |
| [adr/](adr/) | **Why** did we choose this? | Architecture Decision Records — immutable once accepted; superseded, never edited |
| [design/](design/) | **How** does it fit together? | Living documents describing the current architecture |
| [specs/](specs/) | **What exactly** is the contract? | Precise, testable interface definitions |
| [plans/](plans/) | **When/in what order** do we build? | Roadmaps and phase plans; updated as work lands |

## Index

### Decisions (ADRs)

- [0001 — Record architecture decisions](adr/0001-record-architecture-decisions.md)
- [0002 — Agent-portable instruction surface](adr/0002-agent-portable-instruction-surface.md)
- [0003 — Verify gate, risk paths and corrections](adr/0003-verify-gate-risk-paths-and-corrections.md)
- [0004 — Separate the delivery engine from the orchestrator](adr/0004-separate-the-delivery-engine-from-the-orchestrator.md)
- [0005 — Run the pipeline with acp-runner](adr/0005-run-the-pipeline-with-acp-runner.md)
- [0006 — Bind every gate to one commit](adr/0006-bind-every-gate-to-one-commit.md)
- [0007 — Keep credentials from agents and sandbox the reviewer](adr/0007-keep-credentials-from-agents-and-sandbox-the-reviewer.md)
- [0008 — Keep each run in a folder with one supervisor](adr/0008-keep-each-run-in-a-folder-with-one-supervisor.md)
- [0009 — Give callers keys, outcomes and next commands](adr/0009-give-callers-keys-outcomes-and-next-commands.md)
- [0010 — Label a pull request only after quiet checks](adr/0010-label-a-pull-request-only-after-quiet-checks.md)
- [0011 — Test the pipeline with fake agents in the gate](adr/0011-test-the-pipeline-with-fake-agents-in-the-gate.md)
- [0012 — Remove workspaces but keep run records](adr/0012-remove-workspaces-but-keep-run-records.md)
- [0013 — Define discovery results before running discoveries](adr/0013-define-discovery-results-before-running-discoveries.md)
- [0014 — Put the runner behind an internal interface](adr/0014-put-the-runner-behind-an-internal-interface.md)
- [0015 — Run discoveries read-only with sandboxed Codex](adr/0015-run-discoveries-read-only-with-sandboxed-codex.md)

### Org-wide decisions

- [Org-wide decisions (frostyard/core ADRs)](org-adrs.md)

### Guides

- [Use deliver](guide.md) — by hand, from an orchestrator, with a bot account, and the removal of old workspaces
- [After you create a repository from this template](new-repository.md) — GitHub settings

### Design

- [Product vision](design/vision.md) — intended users, experience and scope (draft)
- [Delivery pipeline](design/delivery-pipeline.md) — the steps, the gates and what each part may do
- [Run engine](design/run-engine.md) — runs, attempts, the supervisor, the runner and the workspace
- [Agent-ready repository](design/agent-ready-repository.md) — how this repository is set up for agents

### Specs

- [Command line](specs/cli.md) — commands, JSON, outcomes and error codes
- [Run folder](specs/run-folder.md) — the files of one run
- [Discovery result](specs/discovery-result.md) — the result of a read-only investigation, with ranked findings and their specs

### Plans

- [Roadmap](plans/roadmap.md)

## Conventions

- **New docs start from their category's `TEMPLATE.md`** (in each directory).
- New decision → new ADR with the next number; if it reverses an old one, mark
  the old one `Superseded by NNNN` rather than editing it.
- Design docs are updated in place to always reflect reality.
- Specs change only alongside the code that implements them.
- Cross-links between categories are mandatory in both directions — see the
  documentation rules in [AGENTS.md](../AGENTS.md) (CLAUDE.md/GEMINI.md are
  symlinks to it, ADR-0002).
- Adding a doc means adding it to the index above.
