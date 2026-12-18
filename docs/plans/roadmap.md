# Plan: Roadmap

This plan takes `deliver` from a trial on one machine to a service that an orchestrating agent can use without supervision.

## Phase 1 — Engine and command line (done 2026-12-17)

- The fixed pipeline: [design: delivery pipeline](../design/delivery-pipeline.md).
- Runs, outcomes, `resume` and `revise`: [design: run engine](../design/run-engine.md), [spec: command line](../specs/cli.md), [spec: run folder](../specs/run-folder.md).
- **Done when:** a spec becomes a checked and reviewed commit on a local git remote with the real agents, and a `revise` updates it.

## Phase 2 — Trial on GitHub (done 2026-12-17)

- One real delivery, [frostyard/updex#581](https://github.com/frostyard/updex/pull/581). It passed every gate and every required check, and it was merged. The label did not stay, because `ready` did not see a running Copilot review ([ADR-0010](../adr/0010-label-a-pull-request-only-after-quiet-checks.md)). `ready` now reads both lists of checks.
- A second delivery, [frostyard/updex#582](https://github.com/frostyard/updex/pull/582). The label stayed.
- One `revise` of #582. The label and "ready" went away before the new commit arrived, the new commit passed every gate, and the label came back and stayed.
- Not seen on a real pull request yet: `revise --from-pr`, and the label after a Copilot review, because #582 removes that review from updex.
- **Done when:** a pull request that `deliver` opened keeps the label `ready-for-human`, and a revised commit gets it again.

## Phase 3 — Run without supervision

- A bot account through `GH_TOKEN` ([guide](../guide.md#use-a-bot-account)).
- A VM without other secrets, because Claude has no sandbox ([ADR-0007](../adr/0007-keep-credentials-from-agents-and-sandbox-the-reviewer.md)).
- A time limit for an agent turn, and a limit for runs at the same time.
- A rule for old run folders: done 2026-12-17 with `prune` and a daily timer ([ADR-0012](../adr/0012-remove-workspaces-but-keep-run-records.md)).
- **Done when:** an orchestrating agent delivers 5 tasks in the VM, and no person touches the VM.

## Phase 4 — Network listener

- A service that calls `internal/engine` ([design: run engine](../design/run-engine.md#operational-notes)), with its own authentication.
- Before it: transcripts of what a caller sees, and the runner behind an internal interface, with acp-runner as the only runner. Done 2026-12-18 ([ADR-0014](../adr/0014-put-the-runner-behind-an-internal-interface.md), [design: run engine](../design/run-engine.md#design)).
- `resume` of interrupted runs after a restart.
- **Done when:** a request from another machine starts a run, and the run survives a restart of the service.

## Later / ideas

- Read-only investigations of a repository that propose specs. The result format and its checks exist ([ADR-0013](../adr/0013-define-discovery-results-before-running-discoveries.md), [spec: discovery result](../specs/discovery-result.md)), and `deliver discover` runs one investigation with sandboxed Codex ([ADR-0015](../adr/0015-run-discoveries-read-only-with-sandboxed-codex.md), [command line: discover](../specs/cli.md#discover)). Pilot scans of real repositories, scheduling and other consumers are not built.
- A container for each run, which would also hold Claude.
- Settings for each repository, such as the models and the limits of the loops.
- Releases with svu, and a documentation site ([org-wide decisions](../org-adrs.md#when-they-apply)). Both start to matter when somebody installs `deliver` without a checkout.

## Open questions

- **Who limits repeated revisions?** Today, only the caller. Decide by phase 3.
- **Should `--from-pr` read review bots?** Today, it reads only people with a role in the repository. Decide by phase 3.

## References

- Implements: [design: delivery pipeline](../design/delivery-pipeline.md), [design: run engine](../design/run-engine.md), [design: product vision](../design/vision.md), [spec: command line](../specs/cli.md), [spec: run folder](../specs/run-folder.md), [spec: discovery result](../specs/discovery-result.md)
