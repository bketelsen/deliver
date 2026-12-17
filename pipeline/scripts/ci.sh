#!/usr/bin/env bash
# Wait until every required check on GitHub passes for the reviewed commit.
. "$(dirname "$0")/pr-lib.sh"

# GitHub lists a check only after it starts, so get the names from the branch
# rules. Otherwise a required check that has not started would look like a pass.
rules=$(gh api --paginate "repos/$GITHUB_REPO/rules/branches/$BASE_BRANCH" \
  --jq '.[] | select(.type == "required_status_checks") | .parameters.required_status_checks[].context') ||
  stop ready-failed "cannot read the branch rules of $GITHUB_REPO"
# Older branch protection. It is readable only for admins, and often absent.
classic=$(gh api "repos/$GITHUB_REPO/branches/$BASE_BRANCH/protection/required_status_checks" \
  --jq '.contexts[]' 2>/dev/null) || classic=''
expected=$(printf '%s\n%s\n' "$rules" "$classic" | jq -Rn '[inputs | select(. != "")] | unique')

# Keep the end of each failed job's log. `revise` gives it to the fixer.
save_logs() {
  local name url
  jq -r '.checks[] | select(.required and .state == "fail") | [.name, .url] | @tsv' <<<"$pr" |
    while IFS=$'\t' read -r name url; do
      printf '\n### %s\n%s\n' "$name" "$url"
      [[ ! $url =~ /job/([0-9]+) ]] ||
        gh api "repos/$GITHUB_REPO/actions/jobs/${BASH_REMATCH[1]}/logs" 2>/dev/null | tail -n 120 || true
    done >"$HANDOFF/ci-failure.log"
}

started=$SECONDS
while :; do
  read_pr
  # Without required checks, every check counts.
  pr=$(jq --argjson expected "$expected" '
    (.checks | map(.required) | any) as $any
    | .checks |= map(.required = (.required or (.name | IN($expected[])) or (($expected == []) and ($any | not))))
    | .missing = $expected - [.checks[].name]' <<<"$pr")
  failed=$(list '.checks[] | select(.required and .state == "fail")')
  if [ -n "$failed" ]; then
    save_logs
    stop ci-failed "ci: required checks failed on $pr_url, which stays a draft:
$failed"
  fi
  waiting=$(names '.missing[], (.checks[] | select(.required and .state == "pending") | .name)')
  passed=$(jq '[.checks[] | select(.required)] | length' <<<"$pr")
  [ -n "$waiting" ] || [ "$passed" -eq 0 ] || break
  # GitHub starts no pull_request workflow while there is a conflict.
  [ "$(jq -r .mergeable <<<"$pr")" != CONFLICTING ] || stop conflict "ci: $pr_url conflicts with $BASE_BRANCH"
  [ -n "$waiting" ] || [ $((SECONDS - started)) -lt $((settle * 4)) ] ||
    stop ci-timeout "ci: $GITHUB_REPO started no checks for $pr_url, so nothing on GitHub vouches for it"
  wait_or_fail "${waiting:-any check to start}"
done
echo "ci: $passed check(s) passed on ${reviewed:0:12}"
