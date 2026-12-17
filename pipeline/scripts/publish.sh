#!/usr/bin/env bash
# Push and open or update the PR, but only for the exact commit that passed both
# gates. This and the steps after it are the only ones with GitHub credentials.
# Safe to run twice.
. "$(dirname "$0")/lib.sh"

head=$(git rev-parse HEAD)
[ "$head" = "$(cat "$GATES/verified" 2>/dev/null)" ] || stop publish-failed "publish: $head did not pass '$CHECK'"
[ "$head" = "$(cat "$GATES/reviewed" 2>/dev/null)" ] || stop publish-failed "publish: $head was not reviewed"
[ -z "$(git status --porcelain)" ] || stop publish-failed "publish: the workspace has uncommitted changes"

title=$(jq -r .title "$HANDOFF/spec.json")
issue=$(jq -r '.issue // empty' "$HANDOFF/spec.json")
body=$GATES/pr-body.md
{
  cat "$HANDOFF/pr.md"
  printf '\n\n---\n\n'
  printf 'Written by Claude and reviewed by Codex in an automated pipeline.\n\n'
  # shellcheck disable=SC2016
  printf -- '- `%s` passed on %s\n' "$CHECK" "$head"
  printf -- '- Review: %s\n' "$(jq -r .summary "$HANDOFF/review-last.json")"
  jq -r '.findings[] | "  - \(.file // "general")\(if .line then ":\(.line)" else "" end): \(.message)"' "$HANDOFF/review-last.json"
  [ -z "$issue" ] || printf -- '- Source: #%s\n' "$issue"
} >"$body"

if [ "$PUBLISH" != 1 ]; then
  echo "publish: dry run, nothing was pushed"
  exit 0
fi

# For GitHub, use gh's identity. Then GH_TOKEN alone decides who pushes.
git_remote() {
  git -c credential.https://github.com.helper= \
    -c credential.https://github.com.helper='!gh auth git-credential' "$@"
}

ref=refs/heads/$BRANCH
pushed=$(cat "$GATES/pushed" 2>/dev/null || true)
remote=$(git_remote ls-remote "$REMOTE_URL" "$ref") || stop publish-failed "publish: cannot read $REMOTE_URL"
remote=${remote%%[[:space:]]*}

pr=''
if [ -n "$GITHUB_REPO" ]; then
  pr=$(gh pr list -R "$GITHUB_REPO" --head "$BRANCH" --state open --json url,isDraft,labels --jq '.[0] // empty') ||
    stop publish-failed "publish: cannot list pull requests of $GITHUB_REPO"
fi

if [ "$remote" != "$head" ]; then
  [ "$remote" = "$pushed" ] ||
    stop pr-moved "publish: $BRANCH on the remote is at ${remote:-nothing}, not at ${pushed:-nothing}. Somebody else changed it, so it was left alone."
  # The label and "ready" vouch for the old commit, so take them back first.
  if [ -n "$pr" ]; then
    url=$(jq -r .url <<<"$pr")
    if jq -e --arg l "$READY_LABEL" 'any(.labels[]; .name == $l)' <<<"$pr" >/dev/null; then
      gh pr edit "$url" --remove-label "$READY_LABEL" >/dev/null || stop publish-failed "publish: cannot remove the label from $url"
    fi
    if [ "$(jq -r .isDraft <<<"$pr")" = false ]; then
      gh pr ready "$url" --undo >/dev/null || stop publish-failed "publish: cannot make $url a draft again"
    fi
  fi
  git_remote push --quiet --force-with-lease="$ref:$remote" "$REMOTE_URL" "$head:$ref" ||
    stop publish-failed "publish: cannot push $BRANCH to $REMOTE_URL"
fi
# The file's time is the time of the push, so do not touch it without one.
[ "$pushed" = "$head" ] || echo "$head" >"$GATES/pushed"
[ -n "$GITHUB_REPO" ] || { echo "publish: pushed $BRANCH; not a GitHub remote, so no PR"; exit 0; }

if [ -n "$pr" ]; then
  url=$(jq -r .url <<<"$pr")
  gh pr edit "$url" --title "$title" --body-file "$body" >/dev/null || stop publish-failed "publish: cannot update $url"
else
  url=$(gh pr create -R "$GITHUB_REPO" --draft --base "$BASE_BRANCH" --head "$BRANCH" \
    --title "$title" --body-file "$body") || stop publish-failed "publish: cannot open a pull request in $GITHUB_REPO"
fi
echo "$url" >"$GATES/pr-url"

# GitHub updates the pull request a moment after a push.
for _ in $(seq 30); do
  [ "$(gh pr view "$url" --json headRefOid --jq .headRefOid)" != "$head" ] || { echo "publish: $url"; exit 0; }
  sleep "${POLL_SECONDS:-2}"
done
stop publish-failed "publish: $url does not show $head after the push"
