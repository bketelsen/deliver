# 0010 — Label a pull request only after quiet checks

- **Status:** Accepted
- **Date:** 2026-12-17

## Context

The label `ready-for-human` tells the owner that a pull request is worth their
time. It is wrong if a required check is red, or if the commit changed after the
label.

GitHub lists a check only after it starts, so "all listed checks passed" can be
true too early. To mark a pull request as ready can start more checks. In
repositories with
[core ADR-0077](https://github.com/frostyard/core/blob/main/docs/adr/0077-bind-ready-for-human-to-the-head-commit.md),
a workflow removes the label if any check at the head is not green when the
label arrives.

GitHub has two lists of checks. The GraphQL rollup says which checks are
required, but it leaves out some checks, such as the one of a Copilot review
that starts when a pull request becomes ready. The REST list has them all, and
the workflow of core ADR-0077 reads that list.

## Decision

- `publish` opens a draft.
- `ci` reads the names of the required checks from the branch rules and waits
  until each of them passed on the reviewed commit. If there are none, every
  check counts, and at least one must run.
- `ready` marks the pull request as ready, waits until no check runs, adds the
  label, waits again, and confirms that the label is still there.
- Both steps read both lists: required checks come from GraphQL, and a check
  that only REST knows also counts as running or failed.
- `revise` removes the label and goes back to a draft before it pushes a new
  commit.
- The label is configurable, and an empty label turns it off. The run looks for
  it before an agent starts.
- Nothing in `deliver` merges or approves.

## Consequences

- The label is a statement about one commit: check, review and required checks
  all passed.
- A run with a pull request takes as long as the slowest required check. The
  limit for each wait is `--ci-timeout`.
- A slow review bot delays the label until it is done.
- A failed check that is not required does not stop the label here, but in a
  repository with core ADR-0077 the workflow removes the label, and the run ends
  with `ready-failed`.

## Alternatives considered

- **`gh pr checks --watch`:** it does not know a required check that has not
  started. Rejected.
- **GitHub's auto-merge:** the owner wants to look first. Rejected.
- **The label directly after the push:** it would ask for a review of code that
  can still fail. Rejected.

## References

- Shapes: [design: delivery pipeline](../design/delivery-pipeline.md), [design: product vision](../design/vision.md), [roadmap](../plans/roadmap.md), [`pipeline/scripts/ci.sh`](../../pipeline/scripts/ci.sh), [`pipeline/scripts/ready.sh`](../../pipeline/scripts/ready.sh)
- Builds on: [ADR-0006](0006-bind-every-gate-to-one-commit.md)
