# Spec: Run folder

This contract governs the files of one run. Its consumers are the engine, the scripts in `pipeline/scripts/` and the prompts in `pipeline/prompts/`. A caller reads the [status](cli.md#status) instead.

## Interface

A run is the folder `<runs>/<id>/`, where the ID matches `^[a-z0-9][a-z0-9._-]*-[0-9a-f]{10}$`.

| Path | Writer | Content |
| --- | --- | --- |
| `request.json` | engine | The request of `start` |
| `setup.json` | engine | `github`, `base_branch`, `base_sha`, `branch`, `check` |
| `lock`, `pid` | engine | The lock and the process ID of the supervisor |
| `repo/` | engine, agents, `verify` | The workspace, until `prune` |
| `pruned.json` | `prune` | `at` and `reason` of the removal of `repo/` |
| `handoff/` | agents and scripts | What the steps pass on |
| `gates/` | scripts | Which commit passed what |
| `attempts/<n>/` | engine, acp-runner, scripts | One attempt, from 1 |

Files in `handoff/`:

| File | Writer | Content |
| --- | --- | --- |
| `spec.json` | engine | The spec |
| `pr.md` | Claude | Body of the pull request |
| `question.md` | Claude | A question; ends the run with `needs-info` |
| `feedback.md` | engine | What `revise` asks for |
| `review.json` | Codex | `verdict` (`approve`, `request-changes`), `summary`, `findings` |
| `review-last.json` | `review` | The last review with a valid form |
| `review-reply.md` | Claude | Why a finding is wrong |
| `check.log` | `baseline`, `verify` | The last output of the check |
| `ci-failure.log` | `ci` | The end of the logs of the failed jobs |

Files in `gates/`:

| File | Writer | Content |
| --- | --- | --- |
| `verified` | `verify` | The commit that passed the check |
| `reviewed` | `review` | The commit that the reviewer read |
| `pushed` | `publish` | The commit on the remote branch; its file time is the time of the push |
| `pr-url` | `publish` | URL of the pull request |
| `pr-body.md` | `publish` | The body as published |

Files in `attempts/<n>/`:

| File | Writer | Content |
| --- | --- | --- |
| `attempt.json` | engine | `number`, `entry` (`start`, `publish`, `fix`), `publish`, `feedback`, `started_at`, `runner`, `state_format` |
| `prepared` | supervisor | Marks that the workspace is ready |
| `log` | supervisor, acp-runner | The output |
| `state/` | the runner | Its own state; for `acp-runner-journal`, acp-runner's journal |
| `stop.json` | scripts | `outcome` and `reason` of a failed step |
| `cancel` | engine | Marks a wanted stop |
| `result.json` | supervisor | `outcome`, `reason`, `finished_at` |

Environment of the scripts:

| Variable | Value |
| --- | --- |
| `HANDOFF`, `GATES`, `ATTEMPT` | Folders of this run |
| `ENTRY` | Entry of the attempt |
| `REMOTE_URL`, `GITHUB_REPO` | Where to push; the second is empty for other remotes |
| `BASE_BRANCH`, `BASE_SHA`, `BASE`, `BRANCH` | Base and branch; `BASE` is for the check of the repository |
| `CHECK`, `CHECK_TIMEOUT`, `SKIP_BASELINE`, `PROTECTED` | The check and the pattern of protected files |
| `PUBLISH`, `READY_LABEL`, `CI_TIMEOUT` | Options of the request |

## Rules

- `request.json` never changes. Nor does `attempt.json` after the engine wrote it.
- `runner` and `state_format` name the runner of the attempt and the format of `state/`. The engine writes `acp-runner` and `acp-runner-journal`. An attempt without both fields is from before them, and reads as `acp-runner` with `acp-runner-journal`. The engine refuses to read or continue an attempt with another pair.
- Whoever works on a run holds an exclusive `flock` on `lock`. A run without a held lock does not work.
- The supervisor writes `result.json` before it releases the lock.
- `gates/verified` and `gates/reviewed` are removed at the start of each `verify`.
- `publish` pushes only a commit that equals both `gates/verified` and `gates/reviewed`.
- `prune` holds the lock, and writes `pruned.json` before it removes `repo/`. A run with `pruned.json` never works again.
- The workspace has no git remote.
- `review.json` has the verdict `request-changes` if and only if a finding is `blocking`.
- No file holds a credential.

## References

- Rationale: [ADR-0006](../adr/0006-bind-every-gate-to-one-commit.md), [ADR-0008](../adr/0008-keep-each-run-in-a-folder-with-one-supervisor.md), [ADR-0012](../adr/0012-remove-workspaces-but-keep-run-records.md), [ADR-0014](../adr/0014-put-the-runner-behind-an-internal-interface.md)
- Context: [design: run engine](../design/run-engine.md), [design: delivery pipeline](../design/delivery-pipeline.md)
- Built in: [roadmap, phase 1](../plans/roadmap.md)
