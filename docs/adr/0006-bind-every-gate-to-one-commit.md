# 0006 — Bind every gate to one commit

- **Status:** Accepted
- **Date:** 2026-12-17

## Context

A repository has a mandatory check, usually `make ci` or `make verify`. An
agent can say that it ran the check, run it before its last edit, or change what
the check does. A reviewer can read one state of the code while another state
goes into the pull request.

## Decision

A script, not an agent, runs each gate, and each gate records the commit that it
accepted.

- `verify` squashes the work into one commit on the base, runs the check on it,
  and writes the commit ID to `gates/verified` only if the check passes and
  leaves the workspace clean.
- `review` records the reviewed commit in `gates/reviewed` and puts back the
  verified commit if the reviewer changed anything. `gate` stops on any finding
  with the severity `blocking`.
- `publish` refuses a commit that is not equal to both records.
- The check is fixed before an agent runs: the request's `--check`, else
  `make ci`, else `make verify`. A repository with none of them cannot be used.
- A change to a Makefile, a workflow or the golangci-lint config fails
  `verify`, unless the request has `--allow-gate-changes`.
- `baseline` runs the check on the base commit first, so that a broken base is
  its own outcome and costs no tokens.
- Every fix goes back to `verify`, and so through a new review. The limits are 3
  fixes after a failed check and 2 after a blocking review.

## Consequences

- The pull request holds exactly the commit that passed both gates.
- A run always has one commit. The steps in between are lost.
- The check runs at least twice, for the base and for the change. In a slow
  repository, `--skip-baseline` saves one run.
- Work on the gates of a repository needs an explicit option.
- The list of protected files is fixed. A check that another file defines, such
  as a script that the Makefile calls, is not protected; the reviewer must see
  that change.

## Alternatives considered

- **An instruction in the prompt:** nothing enforces it. Rejected.
- **Git hooks:** an agent can skip them, and they do not cover the review.
  Rejected.
- **Only the checks on GitHub:** they run after the pull request exists, and
  some repositories require the local check first. Rejected as the only gate;
  [ADR-0010](0010-label-a-pull-request-only-after-quiet-checks.md) uses them in
  addition.

## References

- Shapes: [design: delivery pipeline](../design/delivery-pipeline.md), [design: product vision](../design/vision.md), [spec: run folder](../specs/run-folder.md), [`pipeline/scripts/verify.sh`](../../pipeline/scripts/verify.sh), [`pipeline/scripts/publish.sh`](../../pipeline/scripts/publish.sh)
- Builds on: [ADR-0005](0005-run-the-pipeline-with-acp-runner.md)
