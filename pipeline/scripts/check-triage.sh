#!/usr/bin/env bash
# triage.json must have the agreed shape. The message goes back to the agent.
. "$(dirname "$0")/lib.sh"

f=$HANDOFF/triage.json
[ -s "$f" ] || stop agent-failed "triage: $f is missing"
jq -e . "$f" >/dev/null || stop agent-failed "triage: $f is not valid JSON"
jq -e '
  def text: type == "string" and test("\\S");
  (.decision | IN("ready", "needs-info", "reject")) and (.reason | text)
  and (.decision != "ready" or (.spec |
    (.title | text and (contains("\n") | not)) and (.description | text)
    and (.acceptance | type == "array" and length > 0 and all(.[]; text))
  ))' "$f" >/dev/null ||
  stop agent-failed "triage: $f needs a decision (ready, needs-info or reject) and a reason; ready also needs a spec with a one-line title, a description and an acceptance list"
