# Spec: Discovery result

This contract governs the result of one read-only investigation of one
repository at one commit. A producer writes it as one JSON object. An
orchestrator reads it to decide what to deliver, and passes the spec of a
finding to [`deliver start`](cli.md). The Go type is `Discovery` in
[`internal/engine/discovery.go`](../../internal/engine/discovery.go);
`ParseDiscovery` reads and checks a result.
[`deliver discover`](cli.md#discover) produces it, and accepts an answer of
its agent only if `ParseDiscovery` accepts it.

## Interface

| Field | Type | Required | Constraints |
| --- | --- | --- | --- |
| `version` | integer | yes | `1` |
| `repo` | string | yes | One line. The repository, in a form that `deliver start --repo` accepts |
| `revision` | string | yes | The full commit hash that was read: 40 or 64 lowercase hexadecimal characters |
| `focus` | string | yes | One line. What the investigation looked at |
| `status` | string | yes | `complete` or `incomplete` |
| `failure` | string | if `incomplete` | Why the investigation did not finish. Absent or empty if `complete`. `null` is refused |
| `limit` | integer | yes | The most findings the result may hold, from 1 to 20 |
| `specs` | integer | yes | How many top findings need a spec, from 0 to `limit`. Absent or `null` is refused |
| `findings` | array | yes | The findings, most important first. `[]` for none; `null` is refused |

A finding:

| Field | Type | Required | Constraints |
| --- | --- | --- | --- |
| `key` | string | yes | The problem's identifier: `^[a-z0-9]+(-[a-z0-9]+)*$`, at most 64 characters, unique in the result |
| `title` | string | yes | One line |
| `evidence` | array of strings | yes | At least one; none empty. Where and what, for example `server/handler.go:42 drops the error` |
| `rationale` | string | yes | Not empty. Why the problem matters |
| `spec` | object | see rules | A spec as `deliver start --spec` takes it: `title`, `description`, `acceptance`, `out_of_scope`, `issue` ([command line](cli.md#spec-file)). Absent if none; `null` is refused |

```json
{
  "version": 1,
  "repo": "example/widgets",
  "revision": "0123456789abcdef0123456789abcdef01234567",
  "focus": "error handling in the HTTP server",
  "status": "complete",
  "limit": 5,
  "specs": 3,
  "findings": []
}
```

More examples, each valid:
[`internal/engine/testdata/discovery/`](../../internal/engine/testdata/discovery/).

## Rules

- A reader refuses a `version` other than `1`, a field that this spec does not
  name (in the result, a finding or a spec), and data after the object. Field
  names are case sensitive: `SPECS` is not `specs`, and is refused.
- No object (the result, a finding or a spec) holds the same field twice.
- `status: complete` with `findings: []` means that the investigation finished
  and found nothing. `status: incomplete` means that it did not finish, with or
  without findings; `failure` says why. No other combination is valid.
- The order of `findings` is the rank. The first is the most important.
- `findings` holds at most `limit` entries.
- No two findings have the same `key`. A producer gives the same problem the
  same `key` in every investigation of the repository.
- Each of the first `min(specs, number of findings)` findings has a `spec`.
  A finding below them may have one.
- Each `spec` that is present passes the checks of `deliver start`: `title` is
  one line, `description` is not empty, `acceptance` lists at least one
  statement and none is empty, `issue` is not negative.
- An optional field (`failure`, or the `spec` of a finding) is either absent
  or holds a value of its type. `null` is refused, because a Go reader would
  read it as absent and drop it when it writes the result back.
- A reader accepts no part of a result that has a problem. It checks in two
  stages. First it decodes the JSON and checks the names and the presence of
  fields: malformed JSON, a value of the wrong type, an unknown or repeated
  field, a missing or `null` `specs`, a `null` optional field and data after
  the object. This stage stops at the first problem and reports only that one.
  Then it checks the rules on the decoded result (`Validate`), and reports
  every rule violation in one error. A result with a problem of the first stage
  is not checked against the rules, so fixing that problem can reveal more.

## References

- Rationale: [ADR-0013](../adr/0013-define-discovery-results-before-running-discoveries.md), [ADR-0015](../adr/0015-run-discoveries-read-only-with-sandboxed-codex.md), [ADR-0004](../adr/0004-separate-the-delivery-engine-from-the-orchestrator.md)
- Context: [design: run engine](../design/run-engine.md), [command line: discover](cli.md#discover)
- Built in: [roadmap, later](../plans/roadmap.md#later--ideas)
