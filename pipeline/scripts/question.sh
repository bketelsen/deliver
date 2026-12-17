#!/usr/bin/env bash
# An agent that cannot go on leaves a question for whoever wrote the spec.
. "$(dirname "$0")/lib.sh"
[ ! -s "$HANDOFF/question.md" ] || stop needs-info "$(cat "$HANDOFF/question.md")"
