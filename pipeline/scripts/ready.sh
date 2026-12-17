#!/usr/bin/env bash
# Mark the pull request ready for review and add the label that asks a person
# to look. Safe to run twice.
#
# The order matters. "Ready for review" can start more checks, and some
# repositories (frostyard/core ADR-0077) take the label off again if it arrives
# while any check is running. So wait for quiet before and after the label.
. "$(dirname "$0")/pr-lib.sh"

read_pr
if [ "$(jq -r .draft <<<"$pr")" = true ]; then
  gh pr ready "$pr_url" >/dev/null || stop ready-failed "ready: cannot mark $pr_url ready for review"
  sleep "$settle"
fi
if [ -z "$READY_LABEL" ]; then echo "ready: $pr_url is ready for review (no label configured)"; exit 0; fi

wait_until_quiet
failed=$(list '.checks[] | select(.required and .state == "fail")')
[ -z "$failed" ] || stop ci-failed "ready: required checks failed after $pr_url became ready, so it has no label:
$failed"

gh pr edit "$pr_url" --add-label "$READY_LABEL" >/dev/null || stop ready-failed "ready: cannot add the label '$READY_LABEL' to $pr_url"
sleep "$settle"
wait_until_quiet
jq -e --arg label "$READY_LABEL" '.labels | index($label) != null' <<<"$pr" >/dev/null ||
  stop ready-failed "ready: something removed the label '$READY_LABEL' from $pr_url. Checks that are not green: $(names '.checks[] | select(.state != "pass") | .name')"
echo "ready: $pr_url is ready for review and has the label '$READY_LABEL'"
