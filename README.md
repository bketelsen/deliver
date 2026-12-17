<!-- readme-kind: tool -->
# deliver

[![CI](https://github.com/bketelsen/deliver/actions/workflows/ci.yml/badge.svg)](https://github.com/bketelsen/deliver/actions/workflows/ci.yml)

**A spec goes in. A pull request that earned your time comes out.**

deliver is a command for agents and people who hand coding work to other agents. It runs one fixed pipeline: Claude writes the change, the repository's own check must pass, Codex reviews, and only then a pull request opens. Scripts run the gates, so no agent can skip one.

**Status:** pre-release. It is on trial with real repositories, and its commands can change.

**Documentation:** [guide](docs/guide.md) and [all documents](docs/README.md)

## What it does

- **Forces the mandatory check.** `make ci` or `make verify` must pass on the exact commit that goes into the pull request ([why](docs/adr/0006-bind-every-gate-to-one-commit.md)).
- **Gets a second opinion.** A model from another vendor reviews in a read-only sandbox, and a blocking finding goes back to the author ([pipeline](docs/design/delivery-pipeline.md)).
- **Calls you at the right time.** It waits for the required checks on GitHub, then marks the draft ready and adds the label `ready-for-human` ([why](docs/adr/0010-label-a-pull-request-only-after-quiet-checks.md)).
- **Takes feedback.** `revise` changes the same pull request and passes every gate again ([guide](docs/guide.md)).
- **Fits an orchestrator.** Commands return at once and print JSON with a specific outcome and the possible next commands ([spec](docs/specs/cli.md)).
- **Survives.** A run outlives its caller, and `resume` continues it after a crash ([design](docs/design/run-engine.md)).

## Requirements

Linux, git, make, [mise](https://mise.jdx.dev), and [gh](https://cli.github.com) with a login. Claude Code and Codex must be logged in on the same machine.

## Install

```sh
git clone https://github.com/bketelsen/deliver.git && cd deliver
mise install
mise exec -- make build
```

The program finds its pipeline next to `bin/`, so keep it in the checkout.

## Use

```sh
bin/deliver triage --repo OWNER/REPO --issue 12 | jq .spec > spec.json
bin/deliver start --repo OWNER/REPO --spec spec.json    # a dry run; prints the run ID
bin/deliver wait RUN
bin/deliver resume RUN --publish                        # opens the pull request
bin/deliver revise RUN --from-pr                        # works on the review comments
```

The [guide](docs/guide.md) explains each step, and the [spec](docs/specs/cli.md) lists every option and outcome.

## How it works

[acp-runner](https://github.com/ranvirsingh/acp-runner) runs the steps in [`pipeline/deliver.yaml`](pipeline/deliver.yaml) and talks to both agents over the Agent Client Protocol. The Go program around it keeps each run in a folder with its own supervisor process. Read the designs of the [pipeline](docs/design/delivery-pipeline.md) and the [engine](docs/design/run-engine.md).

## Limits

- **Claude is not sandboxed.** It can run any command as you. Use only specs that you trust, or a machine without other secrets ([why](docs/adr/0007-keep-credentials-from-agents-and-sandbox-the-reviewer.md)).
- An agent turn has no time limit, and nothing limits the number of runs at the same time.
- A check that fetches private modules fails, because it gets no credentials.
- Old workspaces stay until you run `deliver prune` or install its timer ([guide](docs/guide.md#remove-old-workspaces)).

## Develop

```sh
mise install
make ci        # about 5 minutes, no tokens
make sandbox   # after an upgrade in pipeline/package.json; uses a few tokens
```

## Where to go next

- [AGENTS.md](AGENTS.md): the rules for agents and contributors.
- [docs/README.md](docs/README.md): the index of decisions, designs, specs and plans.
- [SECURITY.md](SECURITY.md): report a vulnerability privately.
- [LICENSE](LICENSE): MIT.
