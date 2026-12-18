# Spec: Command line

This contract governs the commands, the JSON and the codes of `bin/deliver`. Its consumers are orchestrating agents and scripts. The methods of `internal/engine` have the same names, data and errors.

## Interface

| Command | Returns | Blocks |
| --- | --- | --- |
| `start --repo R --spec FILE [options]` | status, and `created` | no |
| `status RUN` | status | no |
| `list` | array of status, newest first | no |
| `wait RUN` | status | until the run is not running |
| `logs RUN [--follow] [--check]` | text: the newest attempt, or the last output of the check | with `--follow` |
| `cancel RUN` | status | until the work has stopped |
| `resume RUN [--publish]` | status | no |
| `revise RUN [--feedback FILE] [--from-pr]` | status | no |
| `prune [--older-than AGE] [--dry-run]` | `dry_run`, `freed_bytes`, `removed`, `kept`; see [Prune](#prune) | until it is done |
| `triage --repo R (--request FILE \| --issue N) [--base B]` | `decision`, `reason`, `spec` | until Claude is done |

`FILE` can be `-` for standard input. Options can come before or after `RUN`. `R` is `owner/name`, a git URL, or a local checkout, whose `origin` is used.

Options of `start`:

| Option | Default | Meaning |
| --- | --- | --- |
| `--key` | from the request | Name of this work |
| `--publish` | off | Open a pull request. Without it, the run is a dry run |
| `--base` | the remote's default branch | Base branch |
| `--check` | `make ci`, else `make verify` | The mandatory check |
| `--check-timeout` | `30m` | Limit for one run of the check |
| `--ci-timeout` | `60m` | Limit for each wait for checks on GitHub |
| `--ready-label` | `$READY_LABEL`, else `ready-for-human` | Label at the end; empty for none |
| `--skip-baseline` | off | Do not run the check on the base commit |
| `--allow-gate-changes` | off | Let the change touch the Makefile, workflows and lint config |

Environment:

| Variable | Meaning |
| --- | --- |
| `DELIVER_RUNS` | Folder of the runs. Default: `runs/` next to `bin/` |
| `DELIVER_PIPELINE` | Folder of the pipeline. Default: `pipeline/` next to `bin/` |
| `READY_LABEL` | Default of `--ready-label` |
| `GH_TOKEN` | The GitHub identity that pushes and opens pull requests. Default: the login of `gh` |

### Spec file

```json
{
  "title": "feat(cli): add --quiet to components",
  "description": "what to change and why",
  "acceptance": ["a statement that a reviewer can check"],
  "out_of_scope": ["related work that this must not do"],
  "issue": 12
}
```

| Field | Type | Required | Constraints |
| --- | --- | --- | --- |
| `title` | string | yes | One line; becomes the commit and pull request title |
| `description` | string | yes | Not empty |
| `acceptance` | array of strings | yes | At least 1, none empty |
| `out_of_scope` | array of strings | no | |
| `issue` | integer | no | Positive; the pull request body names it |

### Status

| Field | Type | Meaning |
| --- | --- | --- |
| `created` | boolean | Only from `start`: whether this call made the run |
| `id`, `key`, `repo`, `title` | string | What the run is |
| `state` | string | `running` or `finished` |
| `step` | string | The step that works, or the last one; `setup` before the first |
| `outcome` | string | Only when finished; see below |
| `reason` | string | What went wrong, or the question of the agent |
| `next` | array of strings | Commands that can continue the run |
| `publish` | boolean | Whether this attempt may publish |
| `pr` | string | URL of the pull request |
| `head` | string | The commit that passed the check and the review |
| `review` | object | `verdict`, `summary`, and `findings` with `severity`, `file`, `line`, `message` |
| `attempt` | integer | Number of the newest attempt |
| `steps` | array | `step` and `outcome` of each step of this attempt |
| `created_at`, `started_at`, `finished_at` | string | UTC. `started_at` and `finished_at` are of this attempt |
| `pruned` | object | Only after `prune` removed the workspace: `at`, and `reason` with `merged`, `closed` or `age` |
| `dir` | string | The [run folder](run-folder.md) |

Empty optional fields are left out.

### Outcomes

| Outcome | Meaning | `next` |
| --- | --- | --- |
| `ready-for-human` | The pull request passed everything, is ready, and has the label if one is set | `revise` |
| `pushed` | The same for a remote that is not on GitHub | `revise` |
| `verified` | A dry run passed the check and the review | `resume --publish`, `revise` |
| `needs-info` | The coding agent asks the question in `reason` | `revise` |
| `check-failed` | The check still fails after 3 fixes | `revise` |
| `review-blocked` | The review still blocks after 2 fixes | `revise` |
| `ci-failed` | A required check on GitHub failed | `resume`, `revise` |
| `ci-timeout` | Checks on GitHub took too long or did not start | `resume` |
| `conflict` | The pull request conflicts with its base | `revise` |
| `base-broken` | The check fails without any change | `resume` |
| `setup-failed` | The clone, the label or the check was not usable | `resume` |
| `publish-failed` | The push or the pull request failed | `resume` |
| `ready-failed` | GitHub refused a step after the checks, or something removed the label | `resume` |
| `agent-failed` | An agent gave no usable result | `revise` |
| `cancelled` | `cancel` stopped the run | `resume`, `revise` |
| `interrupted` | The supervisor or an agent stopped without a result, for example after a reboot or a lost login | `resume` |
| `pipeline-changed` | The runbook changed while the run was stopped | `revise` |
| `pr-moved` | Somebody else pushed to the branch | |
| `pr-closed` | The pull request is closed or merged | |
| `unknown` | acp-runner cannot tell whether a repeat is safe | |

`next` is empty for every outcome once the run is pruned.

### Prune

`prune` removes the workspaces that no run needs any more, and reports on each run that still had one. `AGE` is a number with `m`, `h` or `d`; the default is `7d`.

| List | `reason` | Meaning |
| --- | --- | --- |
| `removed` | `merged`, `closed` | The state of the pull request |
| `removed` | `age` | No pull request, and no work for `AGE` |
| `kept` | `running` | Something works on it |
| `kept` | `pr-open` | `revise` can still need the workspace |
| `kept` | `recent` | No pull request, and younger than `AGE` |
| `kept` | `failed` | `message` says why it could not be checked or removed |

Each entry has `id` and `reason`, and where they apply `pr`, `bytes` and `message`.

### Errors

A refused command prints `{"error": {"code": "…", "message": "…"}}` to standard error.

| Code | Meaning |
| --- | --- |
| `invalid-request`, `invalid-spec` | The options or the spec are wrong |
| `key-conflict` | The key belongs to a run with a different request |
| `not-found` | There is no such run |
| `busy` | The run works; wait for it or cancel it |
| `not-running` | `cancel` found nothing to stop |
| `not-allowed` | The outcome does not allow this command |
| `feedback-required` | The outcome does not say what to change, so `revise` needs feedback |
| `no-pr`, `no-feedback` | `--from-pr` found no pull request, or no comment that it may use |
| `agent-failed` | `triage` got no usable answer |
| `not-installed` | The npm packages of the pipeline are missing |
| `prune-incomplete` | `prune` left at least one run with the reason `failed` |
| `internal` | Anything else |

## Rules

- Every command except `logs` and help writes exactly one JSON value to standard output.
- A refused command exits with 1. Every other command exits with 0, whatever the outcome of the run is. The exception is `prune-incomplete`: the report is on standard output, the error is on standard error, and the exit code is 1.
- `prune` removes only the workspace. `start` with the same key still finds the run, and `resume` and `revise` return `not-allowed`.
- `start` with the same key and the same request returns the existing run with `created: false` and changes nothing. `--publish` is not part of the comparison, and it does not change an existing run.
- `start` with the same key and a different request returns `key-conflict`.
- `start`, `resume` and `revise` return before the work ends.
- `resume` and `revise` return `not-allowed` if the status does not list them in `next`.
- `revise` needs feedback after `ready-for-human`, `pushed`, `verified`, `needs-info` and `cancelled`. After the other outcomes, the engine adds the reason itself, and after `ci-failed` also the end of the logs of the failed jobs.
- `--from-pr` uses only reviews and comments since the last push, from authors with the association `OWNER`, `MEMBER` or `COLLABORATOR`.
- A time limit is a positive whole number with `s`, `m` or `h`.

## Derived artifacts

| Artifact | Derivation |
| --- | --- |
| [`drive-deliver` skill](../../.agents/skills/drive-deliver/SKILL.md) | Its table covers every outcome. A test compares the two |
| [Discovery result](discovery-result.md) | The `spec` of a finding is a [spec file](#spec-file), with the same checks |

## References

- Rationale: [ADR-0004](../adr/0004-separate-the-delivery-engine-from-the-orchestrator.md), [ADR-0009](../adr/0009-give-callers-keys-outcomes-and-next-commands.md), [ADR-0012](../adr/0012-remove-workspaces-but-keep-run-records.md)
- Context: [design: run engine](../design/run-engine.md), [design: delivery pipeline](../design/delivery-pipeline.md)
- Built in: [roadmap, phase 1](../plans/roadmap.md)
