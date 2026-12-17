# shellcheck shell=bash
# Shared by the steps that follow a pull request after publish.sh opened it.
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

poll=${POLL_SECONDS:-15}
settle=${SETTLE_SECONDS:-30} # time for GitHub to start the checks of a new event

if [ ! -s "$GATES/pr-url" ]; then
  echo "$(basename "$0" .sh): no pull request in this run, so nothing to do"
  exit 0
fi
pr_url=$(cat "$GATES/pr-url")
reviewed=$(cat "$GATES/reviewed")

case $CI_TIMEOUT in
  *h) limit=$((${CI_TIMEOUT%h} * 3600)) ;;
  *m) limit=$((${CI_TIMEOUT%m} * 60)) ;;
  *) limit=${CI_TIMEOUT%s} ;;
esac
deadline=$((SECONDS + limit))

# One query, so that the head, the label and the checks belong together. Only
# this API says which checks are required.
# shellcheck disable=SC2016
query='query($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) { pullRequest(number: $number) {
    state isDraft headRefOid mergeable
    labels(first: 100) { nodes { name } }
    commits(last: 1) { nodes { commit { statusCheckRollup { contexts(first: 100) {
      pageInfo { hasNextPage }
      nodes {
        ... on CheckRun { databaseId name status conclusion startedAt detailsUrl isRequired(pullRequestNumber: $number)
          checkSuite { workflowRun { workflow { name } } } }
        ... on StatusContext { context state createdAt targetUrl isRequired(pullRequestNumber: $number) }
      } } } } } } } } }'

# Set $pr to { state, draft, head, mergeable, labels, checks: [{ name, state, required, url }] }.
# A check counts once, with its newest run. `state` is pass, pending or fail.
#
# The query above leaves out some checks, such as the one of a Copilot review.
# The REST list has them, and so do workflows that judge the label by that list
# (frostyard/core ADR-0077). So add what only the REST list has.
read_pr() {
  local raw runs tries=0
  until raw=$(gh api graphql -f query="$query" -f owner="${GITHUB_REPO%/*}" -f name="${GITHUB_REPO#*/}" \
    -F number="${pr_url##*/}" 2>&1) &&
    runs=$(gh api --paginate --slurp "repos/$GITHUB_REPO/commits/$reviewed/check-runs?per_page=100" 2>&1); do
    tries=$((tries + 1))
    [ "$tries" -lt 5 ] || stop ready-failed "cannot read $pr_url: ${runs:-$raw}"
    sleep "$poll"
  done
  pr=$(jq --slurpfile runs <(printf '%s' "$runs") '
    .data.repository.pullRequest
    | (.commits.nodes[0].commit.statusCheckRollup.contexts // { nodes: [], pageInfo: {} }) as $c
    | if $c.pageInfo.hasNextPage then error("more than 100 checks") else . end
    | ([$c.nodes[].databaseId | values]) as $known
    | [ $runs[0][].check_runs[] | select(.id | IN($known[]) | not)
        | { name, detailsUrl: .details_url, isRequired: false, startedAt: .started_at,
            status: (.status | ascii_upcase), conclusion: (.conclusion // "" | ascii_upcase) } ] as $hidden
    | { state, draft: .isDraft, head: .headRefOid, mergeable, labels: [.labels.nodes[].name],
        checks: [ $c.nodes + $hidden
          | map({
              name: (.name // .context), url: (.detailsUrl // .targetUrl // ""), required: .isRequired,
              workflow: (.checkSuite.workflowRun.workflow.name // ""), at: (.startedAt // .createdAt // "9"),
              state: (if .context then
                  { SUCCESS: "pass", PENDING: "pending", EXPECTED: "pending" }[.state] // "fail"
                elif .status != "COMPLETED" then "pending"
                elif (.conclusion | IN("SUCCESS", "NEUTRAL", "SKIPPED")) then "pass"
                else "fail" end) })
          | group_by([.workflow, .name])[] | max_by(.at) ] }' <<<"$raw") || stop ready-failed "cannot understand GitHub's answer about $pr_url"
  # Everything here vouches for the reviewed commit only.
  [ "$(jq -r .state <<<"$pr")" = OPEN ] || stop pr-closed "$pr_url is no longer open"
  [ "$(jq -r .head <<<"$pr")" = "$reviewed" ] ||
    stop pr-moved "$pr_url moved to $(jq -r .head <<<"$pr"), which is not the reviewed commit $reviewed"
}

names() { jq -r "[$1] | join(\", \")" <<<"$pr"; }
list() { jq -r "$1 | \"- \\(.name) \\(.url)\"" <<<"$pr"; }

# wait_or_fail <what>: sleep for one poll, or stop at the time limit.
wait_or_fail() {
  [ "$SECONDS" -lt "$deadline" ] || stop ci-timeout "$pr_url: after $CI_TIMEOUT, still waiting for: $1"
  sleep "$poll"
}

# Wait until no check is running, required or not. An event takes a moment to
# start its checks, so look twice, $settle seconds apart.
wait_until_quiet() {
  local quiet=0
  while [ "$quiet" -lt 2 ]; do
    read_pr
    if [ "$(jq '[.checks[] | select(.state == "pending")] | length' <<<"$pr")" -eq 0 ]; then
      quiet=$((quiet + 1))
      [ "$quiet" -ge 2 ] || sleep "$settle"
    else
      quiet=0
      wait_or_fail "$(names '.checks[] | select(.state == "pending") | .name')"
    fi
  done
}
