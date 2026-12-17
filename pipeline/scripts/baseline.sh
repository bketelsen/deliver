#!/usr/bin/env bash
# The base commit must pass its own check. Otherwise the agents would be blamed
# for, and try to repair, failures that they did not cause.
. "$(dirname "$0")/lib.sh"

if [ "$SKIP_BASELINE" = 1 ]; then echo "baseline: skipped"; exit 0; fi
if ! run_check; then
  stop base-broken "baseline: '$CHECK' already fails on ${BASE_SHA:0:12}, before any change:
$(tail -n 40 "$HANDOFF/check.log")"
fi
# Drop files that the check generated, but keep ignored caches.
git reset -q --hard "$BASE_SHA" && git clean -fdq
echo "baseline: '$CHECK' passes on ${BASE_SHA:0:12}"
