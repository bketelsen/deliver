#!/usr/bin/env bash
# discovery.json must be one JSON object about the requested investigation.
# The message goes back to the agent. The engine checks every rule afterwards.
. "$(dirname "$0")/lib.sh"

f=$HANDOFF/discovery.json
[ -s "$f" ] || stop agent-failed "discover: $f is missing"
jq -e 'type == "object"' "$f" >/dev/null 2>&1 || stop agent-failed "discover: $f must hold one JSON object"
jq -e --slurpfile want "$HANDOFF/request.json" '
  . as $got | $want[0] | to_entries | all(.value == $got[.key])' "$f" >/dev/null ||
  stop agent-failed "discover: version, repo, revision, focus, limit and specs in $f must be exactly those in $HANDOFF/request.json"
