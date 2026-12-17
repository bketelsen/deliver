Implement the task in ${{ env.HANDOFF }}/spec.json in the repository in the working directory. Meet every `acceptance` item and stay out of `out_of_scope`.

Follow the repository's own instructions for agents and contributors, including its rules on tests, docs and changelog entries.

Also write the pull request body to ${{ env.HANDOFF }}/pr.md. Follow the repository's pull request template if it has one. State only what is true of your change. The pipeline runs `${{ env.CHECK }}` on the final commit and opens no pull request unless it passes, so you can mark that command as done.

If the task cannot be done as written, because it contradicts itself or the repository, or because a wrong guess would waste the work, stop. Write your question to ${{ env.HANDOFF }}/question.md, with what you found. Do not use this for details that you can decide yourself.

Do not weaken or skip a check to make it pass, and do not change the Makefile or the CI workflows unless the task asks for exactly that. You do not need to commit. Do not push and do not open a pull request: later steps do that.
