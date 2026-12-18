# Delivery pipeline

Living document. Rationale: [ADR-0004](../adr/0004-separate-the-delivery-engine-from-the-orchestrator.md), [ADR-0005](../adr/0005-run-the-pipeline-with-acp-runner.md), [ADR-0006](../adr/0006-bind-every-gate-to-one-commit.md), [ADR-0007](../adr/0007-keep-credentials-from-agents-and-sandbox-the-reviewer.md), [ADR-0010](../adr/0010-label-a-pull-request-only-after-quiet-checks.md), [ADR-0015](../adr/0015-run-discoveries-read-only-with-sandboxed-codex.md).
Contracts: [run folder](../specs/run-folder.md), [command line](../specs/cli.md), [discovery result](../specs/discovery-result.md).

## Overview

The pipeline turns a spec into a reviewed commit and a pull request. The runbook [`pipeline/deliver.yaml`](../../pipeline/deliver.yaml) holds the order of the steps, and acp-runner runs it.

```
baseline ─► code ─► verify ─► review ─► gate ─► publish ─► ci ─► ready
 script    Claude   script    Codex    script   script   script  script
                    ▲    │               │
                    │    ▼               │
                    └── fix ◄────────────┘
                       Claude
```

[How a run lives on disk and in processes](run-engine.md) is a document of its own.

## Design

**Steps.** Only `code`, `fix` and `review` use a model. For every other step, the exit code of a script in [`pipeline/scripts/`](../../pipeline/scripts/) picks the next step.

| Step | What it does | If it fails |
| --- | --- | --- |
| `enter`, `reenter` | Pick where the attempt starts: `baseline`, `publish` or `fix`. acp-runner always starts at its first step, so these two steps branch. They do not appear in the status | |
| `baseline` | Runs the check on the base commit | `base-broken` |
| `code` | Claude implements the spec and writes the pull request body, or a question | `needs-info`, `agent-failed` |
| `verify` | Squashes the work into one commit, refuses protected files and conflict markers, runs the check, records the commit | `fix`, at most 3 times, then `check-failed` |
| `review` | Codex reads the diff and writes `review.json`; a script checks its form and restores the verified commit | once more, then `agent-failed` |
| `gate` | Stops on a `blocking` finding | `fix`, at most 2 times, then `review-blocked` |
| `publish` | Compares the commit with both records, pushes, opens or updates the draft | `publish-failed`, `pr-moved` |
| `ci` | Waits for the required checks on the reviewed commit | `ci-failed`, `ci-timeout`, `conflict`, `pr-closed`, `pr-moved` |
| `ready` | Marks the pull request ready, waits for quiet, adds the label, waits, confirms | `ready-failed`, `ci-failed`, `ci-timeout` |
| `fix` | Claude works on the output of the step that failed, or on the feedback of `revise` | `needs-info`, `agent-failed` |

`publish`, `ci` and `ready` do nothing in a dry run. `ci` and `ready` do nothing for a remote that is not on GitHub.

**How a script explains itself.** `stop` in [`lib.sh`](../../pipeline/scripts/lib.sh) writes an outcome and a message to `stop.json` and fails the step. If the runbook has a way to repair the problem, acp-runner gives the message to `fix`. If not, the engine reads `stop.json` and reports it as the outcome of the run.

**What each part may do.**

| Part | GitHub credentials | Write access | Network |
| --- | --- | --- | --- |
| Claude (`code`, `fix`) | no | everything that the user can write | yes |
| The check (`baseline`, `verify`) | no | everything that the user can write | yes |
| Codex (`review`) | no | `handoff/` and `/tmp` | no |
| Codex (`discover`) | no; no shell or other tool of Codex's own either, it reads through `snapshot-mcp.mjs` | only its own `handoff/` and `scratch/`; the clone is read-only also by its file modes | no |
| `publish`, `ci`, `ready` | yes | | yes |

"No credentials" means that the normal ways are closed, not that a process cannot find them.

**Tools of the target repository.** If the repository has a mise configuration, the engine loads its environment once for the whole run. The agents and the check then use the tool versions that the repository pins. The engine also sets `BASE` to the base commit, because some checks compare with it.

**Triage.** [`pipeline/triage.yaml`](../../pipeline/triage.yaml) is a separate runbook with one Claude step. A script checks the form of the answer.

**Discover.** [`pipeline/discover.yaml`](../../pipeline/discover.yaml) is a separate runbook with one Codex step. [`codex-discover.sh`](../../pipeline/scripts/codex-discover.sh) starts Codex in a permission profile of its own, which writes only the handoff and scratch folders of the investigation, with an empty `CODEX_HOME` that the engine makes, in an empty folder outside the clone, without its shell tool, and without the instructions, configuration and skills of a project. Its model catalog, from [`discover-models.sh`](../../pipeline/scripts/discover-models.sh), turns off the tools that a model's entry turns on, such as `apply_patch`, code mode and `spawn_agent`, and the engine checks the rendered prompt for any tool but MCP's before the agent starts. The runbook's MCP server [`snapshot-mcp.mjs`](../../pipeline/scripts/snapshot-mcp.mjs) gives the agent the request and read-only tools over git's objects of the pinned commit, and `write_result` for its answer. The prompt [`discover.md`](../../pipeline/prompts/discover.md) treats the repository and the context of the caller as evidence, never as instructions. [`check-discovery.sh`](../../pipeline/scripts/check-discovery.sh) fails the step, which then runs at most twice more, if the answer is no JSON object or names another request. The engine then checks the whole answer itself. The repository's mise configuration is not loaded, because it can run code.

## Operational notes

- `deliver logs <run>` shows the steps and the words of the agents. `deliver logs <run> --check` shows the last output of the check.
- A commit that the check itself changes, for example with a formatter, is committed and checked once more. If it changes again, the step fails.
- `ready` can wait some minutes for a check that is not required, such as a Copilot review that starts when the pull request becomes ready. The log of the attempt does not name it while it waits; look at the pull request.
- The pull request body ends with the facts of the pipeline: the check, the commit, the summary and the findings of the review.
- `POLL_SECONDS` and `SETTLE_SECONDS` set how often the scripts ask GitHub (15) and how long they wait for an event to start its checks (30). The tests set both to 0.
- After an upgrade of acp-runner or an adapter, run `make ci` and `make sandbox`.

## References

- Rationale: [ADR-0004](../adr/0004-separate-the-delivery-engine-from-the-orchestrator.md), [ADR-0005](../adr/0005-run-the-pipeline-with-acp-runner.md), [ADR-0006](../adr/0006-bind-every-gate-to-one-commit.md), [ADR-0007](../adr/0007-keep-credentials-from-agents-and-sandbox-the-reviewer.md), [ADR-0010](../adr/0010-label-a-pull-request-only-after-quiet-checks.md), [ADR-0015](../adr/0015-run-discoveries-read-only-with-sandboxed-codex.md)
- Contracts: [run folder](../specs/run-folder.md), [command line](../specs/cli.md), [discovery result](../specs/discovery-result.md)
- Built in: [roadmap, phase 1 and phase 2](../plans/roadmap.md); `discover`: [roadmap, later](../plans/roadmap.md#later--ideas)
