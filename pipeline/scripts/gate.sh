#!/usr/bin/env bash
# The review decides only through this rule: no blocking finding, or no PR.
. "$(dirname "$0")/lib.sh"

blocking=$(jq -r '.findings[] | select(.severity == "blocking")
  | "- \(.file // "general")\(if .line then ":\(.line)" else "" end): \(.message)"' "$HANDOFF/review.json")
[ -z "$blocking" ] || stop review-blocked "gate: the reviewer found blocking problems:
$blocking"
echo "gate: no blocking findings"
