#!/usr/bin/env bash
# Commit the work as one commit on top of the base, then run the check on it.
# Only a commit that passes here is recorded in $GATES/verified.
. "$(dirname "$0")/lib.sh"

rm -f "$GATES/verified" "$GATES/reviewed" "$HANDOFF/review.json"
[ -s "$HANDOFF/pr.md" ] || stop agent-failed "verify: write the pull request body to $HANDOFF/pr.md"

commit() {
  git checkout -q -B "$BRANCH"
  git reset -q --soft "$BASE_SHA"
  git add -A
  local markers
  markers=$(git diff --cached --check | grep 'leftover conflict marker' || true)
  [ -z "$markers" ] || stop check-failed "verify: unresolved conflicts:
$markers"
  ! git diff --cached --quiet || stop agent-failed "verify: the workspace has no changes"
  if [ -n "$PROTECTED" ]; then
    local touched
    touched=$(git diff --cached --name-only --no-renames | grep -E "$PROTECTED" || true)
    [ -z "$touched" ] || stop check-failed "verify: these files define the checks, and this run may not change them. Restore them with 'git checkout $BASE_SHA -- <file>' (or delete them if they are new):
$touched"
  fi
  git -c core.hooksPath=/dev/null commit -q -m "$(jq -r .title "$HANDOFF/spec.json")"
}

commit
# A check can rewrite files (formatters, generators). Then the commit is not
# what passed, so commit the result and check once more.
for pass in 1 2; do
  if ! run_check; then
    cat "$HANDOFF/check.log"
    stop check-failed "verify: '$CHECK' failed. The end of its log:
$(tail -n 40 "$HANDOFF/check.log")"
  fi
  if [ -z "$(git status --porcelain)" ]; then
    git rev-parse HEAD >"$GATES/verified"
    echo "verify: '$CHECK' passed on $(git rev-parse --short=12 HEAD)"
    exit 0
  fi
  [ "$pass" = 2 ] || commit
done
stop check-failed "verify: '$CHECK' changes these files each time it runs:
$(git status --short)"
