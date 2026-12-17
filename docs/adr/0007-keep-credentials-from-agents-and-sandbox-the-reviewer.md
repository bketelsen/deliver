# 0007 — Keep credentials from agents and sandbox the reviewer

- **Status:** Accepted
- **Date:** 2026-12-17

## Context

The agents, and the check that runs code which an agent just wrote, run as the
user who started `deliver`. That user can push and open pull requests.

acp-runner approves every permission request. The built-in modes of codex-acp
always ask for permission, also when the Codex configuration says
`approval_policy = never`. Together, they let Codex leave its sandbox: in a
probe, it wrote to the home folder and used the network. codex-acp follows the
policy only for a named permission profile that Codex itself starts with.

`gh` reads its token from the system keyring even when `GH_CONFIG_DIR` is empty.

## Decision

- The workspace has no git remote.
- Both agents and every check run through `no-credentials.sh`. It removes the
  GitHub tokens from the environment, blocks the keyring, and turns off the git
  credential helpers and SSH. Only `publish`, `ci` and `ready` run with the real
  environment.
- Codex runs through `codex-reviewer.sh` with the permission profile
  `pipeline-review`: it reads everything, writes only to the handoff folder and
  `/tmp`, has no network, and never asks.
- `make sandbox` tests this with the real Codex. It must pass after each upgrade
  of acp-runner or codex-acp.
- Claude has no sandbox.
- Feedback from a pull request reaches an agent only if its author is an owner,
  a member or a collaborator of the repository.

## Consequences

- An eager agent that tries to push or to open a pull request fails.
- This does not stop an agent that looks for credentials on purpose: a process
  of the same user can read `~/.ssh`. A spec from an untrusted source needs a
  machine or a VM without other secrets.
- A check that fetches private modules fails.
- Codex cannot run the check itself. It reads the log of `verify`.

## Alternatives considered

- **Trust the permission prompts of the agents:** the runner answers all of them
  with yes. Rejected.
- **A container for each run:** it would hold Claude too, and it is the stronger
  answer. It needs an image with the tools of each repository. Open in the
  [roadmap](../plans/roadmap.md).

## References

- Shapes: [design: delivery pipeline](../design/delivery-pipeline.md), [`SECURITY.md`](../../SECURITY.md), [`pipeline/scripts/no-credentials.sh`](../../pipeline/scripts/no-credentials.sh), [`pipeline/scripts/codex-reviewer.sh`](../../pipeline/scripts/codex-reviewer.sh)
- Builds on: [ADR-0005](0005-run-the-pipeline-with-acp-runner.md)
