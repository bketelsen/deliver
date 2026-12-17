# Product vision

Status: Draft. The product owner has not approved it. Until then, it is a summary of the decisions and no product direction.

## Who it serves

A maintainer of several repositories who lets agents do much of the work, and the orchestrating agent that plans this work for them. Both want to hand over a clear task and get back a pull request that is worth a person's time.

## What they should be able to do

- Hand over a spec and get a pull request, or a precise reason why there is none.
- Rely on the repository's own mandatory check: no pull request exists without it, whatever an agent says.
- Read the label `ready-for-human` as "look now": check, review by a second model and required checks on GitHub all passed on this commit.
- Ask for a change and get it on the same pull request, through the same gates.
- Lose the connection, the terminal or the machine, and still find out what happened.

## Scope

**It belongs here:** the fixed way from a spec to a pull request, its gates, its state, and an interface that a program can use.

**It does not belong here:** the choice and the order of work, the decision to merge, and deployment.

**Open questions for the product owner:**

- Is it for the owner's repositories only, or also for other people's? The second case needs a sandbox for Claude first.
- Are "Claude writes, Codex reviews" and the loop limits fixed, or a setting of each repository?
- Does a person always merge, or may an orchestrator merge low-risk changes later?
- Does the project stay in `bketelsen`, or move to the `frostyard` organization with its full baseline?

## References

- Decisions behind this draft: [ADR-0004](../adr/0004-separate-the-delivery-engine-from-the-orchestrator.md), [ADR-0006](../adr/0006-bind-every-gate-to-one-commit.md), [ADR-0010](../adr/0010-label-a-pull-request-only-after-quiet-checks.md)
- Order of work: [roadmap](../plans/roadmap.md)
- Approval: none yet
