#!/usr/bin/env bash
# enter.sh <entry>: succeed if this attempt starts at <entry>. Otherwise fail,
# with the feedback as output if there is any.
. "$(dirname "$0")/lib.sh"

[ "$ENTRY" != "$1" ] || exit 0
[ "$ENTRY" != fix ] || cat "$HANDOFF/feedback.md"
exit 1
