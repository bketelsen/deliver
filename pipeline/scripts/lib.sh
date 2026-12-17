# shellcheck shell=bash
# Shared by the step scripts. The runner starts each script in the workspace.
#   $HANDOFF  files that agents read and write (spec, PR body, review)
#   $GATES    files that only these scripts write (which commit passed what)
#   $ATTEMPT  this attempt's folder; stop.json tells `deliver` why a step failed
set -euo pipefail
scripts=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
rm -f "$ATTEMPT/stop.json"

# stop <outcome> <message>: fail this step. The message goes to the next agent
# if the runbook has a way to repair it, and otherwise to the caller of deliver.
stop() {
  jq -n --arg outcome "$1" --arg reason "$2" '{ $outcome, $reason }' >"$ATTEMPT/stop.json"
  printf '%s\n' "$2" >&2
  exit 1
}

# Run the repository's check. Its log is $HANDOFF/check.log.
run_check() {
  local log=$HANDOFF/check.log pid status=0
  "$scripts/no-credentials.sh" \
    timeout --kill-after=30s "$CHECK_TIMEOUT" bash -c "$CHECK" >"$log" 2>&1 </dev/null &
  pid=$!
  # `timeout` leads its own process group, so pass a stop on to it.
  trap 'kill -TERM "$pid" 2>/dev/null; exit 143' TERM INT
  wait "$pid" || status=$?
  trap - TERM INT
  [ "$status" -ne 124 ] || echo "deliver: '$CHECK' hit the $CHECK_TIMEOUT time limit" >>"$log"
  return "$status"
}
