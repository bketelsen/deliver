Work on the change in the working directory. What to do is attached to this message: either the output of a pipeline step that did not accept the change, or feedback from outside the pipeline.

- Step `verify`: the repository's check `${{ env.CHECK }}` failed. The full log is ${{ env.HANDOFF }}/check.log.
- Step `gate`: the reviewer found blocking problems. The full review is ${{ env.HANDOFF }}/review-last.json.
- Step `reenter`: a person, or an agent that acts for one, read the result and wants more. The full text is ${{ env.HANDOFF }}/feedback.md. It can come from GitHub checks or review comments.

The task is in ${{ env.HANDOFF }}/spec.json. The change so far is `git diff ${{ env.BASE_SHA }}`. If that is empty, implement the task now. If files contain conflict markers, the base branch moved: resolve them so that both sides keep their purpose.

Fix the cause of each problem. If a review finding is wrong, leave the code as it is and explain why in ${{ env.HANDOFF }}/review-reply.md, which the reviewer reads next. Keep the pull request body in ${{ env.HANDOFF }}/pr.md true and complete; it follows the repository's template if there is one.

If you cannot go on without an answer from a person, write your question to ${{ env.HANDOFF }}/question.md and stop.

Do not weaken or skip a check to make it pass, and do not change the Makefile or the CI workflows unless the task asks for exactly that. Do not push and do not open a pull request.
