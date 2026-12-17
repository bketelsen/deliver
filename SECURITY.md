# Security Policy

## Supported versions

deliver is a pre-release with no tags. Only the `main` branch gets fixes.

## Reporting a vulnerability

Use GitHub private vulnerability reporting:
https://github.com/bketelsen/deliver/security

Open the Security tab and click **Report a vulnerability**.

Do not open a public issue with the details of a vulnerability. Do not post
credentials in an issue, a pull request or a discussion.

## What counts

The pipeline runs coding agents that act on text from other people. These are
vulnerabilities:

- a way to a push or a pull request around the `verify` or `review` gate;
- a way for an agent or a check to get the GitHub credentials that
  `pipeline/scripts/no-credentials.sh` takes away;
- a way for the Codex reviewer out of its sandbox;
- a comment from a person without a role in the repository that reaches an agent.

Claude, which writes the code, runs without a sandbox. That is a documented
limit ([ADR-0007](docs/adr/0007-keep-credentials-from-agents-and-sandbox-the-reviewer.md)),
not a vulnerability.

## What to include

- The affected commit.
- The impact: what an attacker can do.
- The steps to reproduce it.
