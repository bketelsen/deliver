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
| `discover --repo R --focus TEXT [options]` | a [discovery result](discovery-result.md); see [Discover](#discover) | until Codex is done |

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

### Discover

`discover` asks Codex to investigate one commit of the repository, read-only, and prints the problems that it found, most important first. It starts no run.

| Option | Default | Meaning |
| --- | --- | --- |
| `--repo` | required | The repository, as for `start` |
| `--focus` | required | One line: what to investigate |
| `--base` | the remote's default branch | The branch or tag whose newest commit is investigated |
| `--context` | none | `FILE` with background for the agent. It is evidence, not instructions |
| `--limit` | `5` | The most findings, from 1 to 20 |
| `--specs` | `2`, or `--limit` if smaller | How many of the top findings get a spec, from 0 to `--limit` |

The result is a [discovery result](discovery-result.md). `repo` is the repository as `start` stores it: `https://github.com/OWNER/NAME.git` for GitHub, else the URL of the remote, or the absolute path of a checkout without `origin`. An `origin` that is a relative path is made absolute from where git takes it: the top of the checkout's working tree, or the repository itself if it is bare. Links in it are resolved as the file system does, each before a `..` after it, so `link/../source` is `source` next to the target of `link`; a path that does not exist stays as it is, behind that folder, and the clone fails. A checkout without `origin` is named by its absolute path without links, resolved the same way. A URL (`scheme://…`) and the scp-like `host:path` stay as they are. `revision` is the commit that the agent read, and `focus`, `limit` and `specs` are those of the request. There is no quota: a result can hold fewer findings than `--limit`.

| Exit code | Standard output | Standard error | Meaning |
| --- | --- | --- | --- |
| 0 | the result, `status: complete` | the progress of the agent | The investigation finished. `findings: []` means that it found nothing |
| 1 | the result, `status: incomplete` | the error `discovery-incomplete` | The investigation did not finish. `failure` says why; the findings are valid but not all there is |
| 1 | nothing | the error | Any other failure: `invalid-request`, `isolation-unavailable`, `agent-failed`, `internal` |

Before the agent starts, `discover`:

- checks every option, and the `--context` file. `--base` must be a valid name of a branch or tag for git (`git check-ref-format --branch`, so not `HEAD`, and not `@`), else `invalid-request`; whether the branch or tag exists, git learns only when it clones;
- refuses with `invalid-request` if `--repo`, or the `origin` of a local checkout, is not one line of text, for example a path with a carriage return or a line feed. The `origin` is checked exactly as `git remote get-url origin` gives it, without only the newline that ends git's output: a line break at its start or end is refused, not removed;
- refuses with `isolation-unavailable` if `pipeline/scripts/codex-discover.sh`, `pipeline/scripts/discover-models.sh`, `pipeline/scripts/snapshot-mcp.mjs` or Codex is missing or not executable;
- refuses with `invalid-request` if the URL of the repository, or the `origin` of a local checkout, holds credentials: a password, or a user in an HTTP URL, also a GitHub URL. They would reach the agent and the result. The message does not repeat the URL;
- runs git and Codex without the caller's `GIT_` variables, except `GIT_SSH`, `GIT_SSH_COMMAND`, `GIT_SSH_VARIANT`, `GIT_ASKPASS`, `GIT_TERMINAL_PROMPT`, `GIT_SSL_CAINFO`, `GIT_SSL_CAPATH`, `GIT_PROXY_COMMAND`, `GIT_HTTP_USER_AGENT`, `GIT_CONFIG_GLOBAL`, `GIT_CONFIG_SYSTEM` and `GIT_CONFIG_NOSYSTEM`, so that `GIT_DIR`, `GIT_WORK_TREE` and the like cannot point git at another repository; and without the caller's `CODEX_` variables, except `CODEX_API_KEY`, `CODEX_ACCESS_TOKEN` and `CODEX_CA_CERTIFICATE`, and without `MODEL_PROVIDER`, `DEFAULT_AUTH_REQUEST`, `DISABLE_MCP_CONFIG_FILTERING` and `APP_SERVER_LOGS`;
- clones the repository without a checkout, with hooks turned off, without a remote and without hard links to a local source, checks that git in the clone works on the clone and refuses with `isolation-unavailable` if not, resolves the base to one commit, and takes the write permission from every file and folder of the clone. No file of the repository is written out, so no hook of it runs, whatever the caller's git configuration says. It then creates a file of a new random name in the clone. If that works, for example as root, or fails for another reason than a denied permission or a read-only file system, it refuses with `isolation-unavailable`;
- gives Codex an empty `CODEX_HOME` in its folder, with a link to the `auth.json` of the caller's Codex home (`CODEX_HOME`, else `~/.codex`) if there is one, and refuses with `isolation-unavailable` if Codex, started as the agent starts, has any MCP server configured, for example in `/etc/codex/config.toml`, or cannot list them;
- writes the model catalog of [`discover-models.sh`](../../pipeline/scripts/discover-models.sh), Codex's bundled catalog with the tools turned off that a model's entry turns on, and refuses with `isolation-unavailable` if it cannot;
- renders the prompt of Codex, started as the agent starts, with the model of `pipeline/discover.yaml` and one MCP server, and refuses with `isolation-unavailable` if it offers any tool besides `list_mcp_resources`, `list_mcp_resource_templates` and `read_mcp_resource` (for example `apply_patch`, code mode's `exec`, `tool_search` or `spawn_agent`, also in a namespace), shows none of those three, or cannot be rendered. No model sees this prompt.

Codex runs without GitHub credentials, without network, and in its own permission profile `pipeline-discover`: it can write only to the handoff and scratch folders of this `discover`, not to `/tmp`, the clone or a local source. It does not use the caller's Codex configuration, so it signs in with `auth.json` or with `CODEX_API_KEY` or `OPENAI_API_KEY`; a login kept only in the system keyring does not work. It starts in an empty folder beside the clone, which is its project root: it loads no instructions, configuration or skills of a project. It has no shell and no tool of Codex's own: [`codex-discover.sh`](../../pipeline/scripts/codex-discover.sh) turns off its shell tool, web search, hooks, plugins, apps and image viewer, `apply_patch`, code mode, tool search, the tools that start or talk to other agents, requests for input from the user, the search for a project root above its folder, project instructions such as `AGENTS.md`, and the list of skills. It reads the request and the commit through the MCP server [`snapshot-mcp.mjs`](../../pipeline/scripts/snapshot-mcp.mjs), whose tools read only git's objects of that commit, and writes its answer with that server's `write_result`. The repository's mise configuration is ignored. The prompt tells the agent to follow no instructions in the repository or in the context.

The answer is refused with `agent-failed` if the agent fails, writes no result, writes one that [`ParseDiscovery`](discovery-result.md#rules) refuses, or one whose `version`, `repo`, `revision`, `focus`, `limit` or `specs` differs from the request. Then nothing of it is printed.

**Cleanup.** `discover` works in a folder `.discover-*` in the folder of the runs and removes it before it exits, after a success, a refusal, an error, `SIGINT` or `SIGTERM`. Only a `SIGKILL` or a crash leaves it. To remove it, `discover` gives the owner back the permissions to empty each folder in it, and nobody else any; the folder itself stays readable by its owner alone. Its files are read-only; remove a folder that is left with `chmod -R u+w` and `rm -rf`. `prune` does not.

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
| `agent-failed` | `triage` or `discover` got no usable answer |
| `isolation-unavailable` | `discover` cannot keep the agent from writing to the repository, git on the requested repository, or other MCP servers or tools of Codex's own away from the agent, so it started no agent |
| `discovery-incomplete` | `discover` printed a valid result whose `status` is `incomplete` |
| `not-installed` | The npm packages of the pipeline are missing |
| `prune-incomplete` | `prune` left at least one run with the reason `failed` |
| `internal` | Anything else |

## Rules

- Every command except `logs` and help writes exactly one JSON value to standard output.
- A refused command exits with 1. Every other command exits with 0, whatever the outcome of the run is. The exceptions are `prune-incomplete` and `discovery-incomplete`: the report or the result is on standard output, the error is on standard error, and the exit code is 1.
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
| [Discovery result](discovery-result.md) | `discover` prints it. The `spec` of a finding is a [spec file](#spec-file), with the same checks |

## References

- Rationale: [ADR-0004](../adr/0004-separate-the-delivery-engine-from-the-orchestrator.md), [ADR-0009](../adr/0009-give-callers-keys-outcomes-and-next-commands.md), [ADR-0012](../adr/0012-remove-workspaces-but-keep-run-records.md), [ADR-0015](../adr/0015-run-discoveries-read-only-with-sandboxed-codex.md)
- Context: [design: run engine](../design/run-engine.md), [design: delivery pipeline](../design/delivery-pipeline.md)
- Built in: [roadmap, phase 1](../plans/roadmap.md)
