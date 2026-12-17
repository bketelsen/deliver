#!/usr/bin/env bash
# review.json must have the agreed shape and apply to the verified commit.
. "$(dirname "$0")/lib.sh"

f=$HANDOFF/review.json
[ -s "$f" ] || stop agent-failed "review: $f is missing"
jq -e . "$f" >/dev/null || stop agent-failed "review: $f is not valid JSON"
jq -e '
  def text: type == "string" and test("\\S");
  (.verdict | IN("approve", "request-changes")) and (.summary | text)
  and (.findings | type == "array" and all(.[];
    (.severity | IN("blocking", "non-blocking")) and (.message | text)))
  and ((.verdict == "request-changes") == any(.findings[]; .severity == "blocking"))
  ' "$f" >/dev/null ||
  stop agent-failed "review: $f needs a verdict (approve or request-changes), a summary and findings with severity and message; request-changes if and only if a finding is blocking"

# A review must not change the code. Put back the commit that passed verify.
verified=$(cat "$GATES/verified")
if [ "$(git rev-parse HEAD)" != "$verified" ] || [ -n "$(git status --porcelain)" ]; then
  echo "review: the reviewer changed the workspace; restoring ${verified:0:12}"
  git checkout -q -f -B "$BRANCH" "$verified" && git clean -fdq
fi
cp "$f" "$HANDOFF/review-last.json"
echo "$verified" >"$GATES/reviewed"
echo "review: $(jq -r '.verdict + ", " + (.findings | length | tostring) + " finding(s). " + .summary' "$f")"
