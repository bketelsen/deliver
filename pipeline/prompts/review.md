Review a change that another agent wrote. You did not write it, so check its claims yourself. The repository is read-only for you, and you have no network. You can write only to ${{ env.HANDOFF }} and /tmp.

- Task: ${{ env.HANDOFF }}/spec.json
- Change: `git diff ${{ env.BASE_SHA }} HEAD`
- Pull request body: ${{ env.HANDOFF }}/pr.md
- Feedback that the author had to handle after an earlier result, if the file exists: ${{ env.HANDOFF }}/feedback.md
- The author's reply to an earlier review, if the file exists: ${{ env.HANDOFF }}/review-reply.md

`${{ env.CHECK }}` already passed on this commit, so do not run it again. The log is ${{ env.HANDOFF }}/check.log. Look for what it cannot catch:

- an acceptance item that is not met, or work outside the task
- wrong behavior, missed edge cases, and broken callers
- tests that would still pass if the change were wrong
- a check, test or threshold that was weakened
- a claim in the pull request body that is not true
- a broken rule from the repository's own instructions or review rubric

A finding is `blocking` if the change should not merge with it, and otherwise `non-blocking`. Do not block on taste.

Write ${{ env.HANDOFF }}/review.json with exactly these fields:

{
  "verdict": "approve | request-changes",
  "summary": "what you checked and what you concluded, in a few sentences",
  "findings": [
    { "severity": "blocking | non-blocking", "file": "path", "line": 1, "message": "the problem, its effect, and a fix" }
  ]
}

Use `request-changes` if and only if there is at least one blocking finding.
