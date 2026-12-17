# 0005 — Run the pipeline with acp-runner

- **Status:** Accepted
- **Date:** 2026-12-17

## Context

The pipeline mixes steps that use a model with steps that must not. Two coding
agents from different vendors take part, each with its own command, login and
session format. The Agent Client Protocol (ACP) gives both the same interface,
and each has an ACP adapter.

[acp-runner](https://github.com/ranvirsingh/acp-runner) reads a YAML runbook
with both kinds of steps. A step with only `run` is a script, and its exit code
picks the next step. The runner limits loops, keeps a journal, and can continue
after a stop. It is a beta with one author.

## Decision

- `pipeline/deliver.yaml` is the pipeline, and acp-runner runs it. Only `code`,
  `fix` and `review` use a model. Every other step is a script.
- Claude writes (`code`, `fix`), and Codex reviews (`review`). The author and
  the reviewer are models from different vendors.
- `pipeline/package.json` pins acp-runner and both adapters to exact versions,
  and `package-lock.json` pins their dependencies.
- The engine uses only the documented interface of acp-runner: `run`, `lint`,
  the exit codes of `--state`, and the journal file.

## Consequences

- The order of the gates is data that a reviewer can read on one page.
- Either agent can change with a few lines of YAML.
- Node.js is a runtime requirement of a Go program.
- An upgrade is a risk: the runner and the adapters decide how permissions
  work. Each upgrade needs `make ci` and `make sandbox`.
- acp-runner approves every permission request of an agent. This project must
  set its own limits
  ([ADR-0007](0007-keep-credentials-from-agents-and-sandbox-the-reviewer.md)).
- If acp-runner is abandoned, the engine needs its own ACP client. The scripts,
  the prompts and the run folder stay usable.

## Alternatives considered

- **An own ACP client in Go:** more code to own before the idea is proven.
  Rejected for now.
- **Each agent's own headless command:** two output formats and two ways to
  handle permissions. Rejected.
- **One model for both roles:** a reviewer shares the blind spots of an author
  that is the same model. Rejected.

## References

- Shapes: [design: delivery pipeline](../design/delivery-pipeline.md), [`pipeline/deliver.yaml`](../../pipeline/deliver.yaml)
- Builds on: [ADR-0004](0004-separate-the-delivery-engine-from-the-orchestrator.md)
