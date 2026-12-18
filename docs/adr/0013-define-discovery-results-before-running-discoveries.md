# 0013 — Define discovery results before running discoveries

- **Status:** Accepted
- **Date:** 2026-12-18

## Context

An orchestrator wants to ask for a read-only investigation of one repository
and to turn what it finds into `deliver` specs. Nothing in `deliver` runs such
an investigation yet, and nothing says what it returns.

The orchestrator must tell an investigation that found nothing from one that
did not finish. Both can end with no findings. A guess there either drops real
problems or reports a broken investigation as a clean repository.

The orchestrator also must be able to start a delivery from a finding without
asking again, so the top findings need specs that `deliver start` accepts. It
must recognize a problem that it saw in an earlier investigation, so each
finding needs a name that does not change between investigations.

## Decision

- `deliver` defines a versioned discovery result, the Go type `Discovery` in
  `internal/engine`, and its [spec](../specs/discovery-result.md). Running an
  investigation is a later decision.
- A result names the repository, the full commit hash it read, and the focus.
- `status` is `complete` or `incomplete`. Only `complete` with no findings
  means that nothing was found. `incomplete` always carries a `failure` that
  says why.
- Findings are ranked by their order. Each has a `key`, a slug that stays the
  same for the same problem, unique in the result; evidence; and a rationale.
- `limit` caps the findings, at most 20. The first `specs` findings, or all of
  them if there are fewer, carry a spec that passes the same checks as the spec
  of `deliver start`. A spec below them is optional, and checked if present.
- A reader refuses unknown fields, a version other than 1, and every rule that
  the spec lists. An optional field is absent or holds a value, never `null`.
- Decoding and the checks of field names and presence stop at the first error.
  Only the check of the rules on a decoded result (`Validate`) reports every
  violation at once.

## Consequences

- The format and its checks exist before any producer, so a producer can be
  tested against fixed examples in `internal/engine/testdata/discovery/`.
- A finding's spec follows every later change of the delivery spec, because it
  is the same type with the same checks.
- A new field needs version 2, because readers refuse unknown fields.
- The key is stable only as far as the producer keeps it so. The format checks
  its shape and its uniqueness in one result, not across results.

## Alternatives considered

- **No findings means success:** cannot tell a broken investigation from a
  clean repository. Rejected.
- **A spec for every finding:** costs work on findings that nobody delivers.
  Rejected.
- **A format of its own for the specs of findings:** two formats that drift
  apart, and specs that `start` refuses. Rejected.

## References

- Shapes: [spec: discovery result](../specs/discovery-result.md), [design: run engine](../design/run-engine.md)
- Built in: [roadmap, later](../plans/roadmap.md#later--ideas)
- Builds on: [ADR-0004](0004-separate-the-delivery-engine-from-the-orchestrator.md), [ADR-0009](0009-give-callers-keys-outcomes-and-next-commands.md)
