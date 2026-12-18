# Use deliver

[Back to the README](../README.md). The exact commands, outcomes and codes are in the [command line spec](specs/cli.md).

## One delivery, by hand

1. Get a spec. Write one ([format](specs/cli.md#spec-file)), or let Claude write it from an issue or an idea:

   ```sh
   bin/deliver triage --repo OWNER/REPO --issue 12 > triage.json
   jq .spec triage.json > spec.json
   ```

   Read `decision` first. `spec` is `null` if Claude turned the request down or has a question.

   Or let Codex look for problems, read-only, and take the spec of a finding ([discover](specs/cli.md#discover)):

   ```sh
   bin/deliver discover --repo OWNER/REPO --focus "error handling" > discovery.json
   jq '.findings[0].spec' discovery.json > spec.json
   ```

   Exit code 1 with `discovery-incomplete` means that the investigation did not finish: an empty list then does not mean that nothing is wrong.

2. Start a dry run. It does everything except the pull request:

   ```sh
   bin/deliver start --repo OWNER/REPO --spec spec.json
   bin/deliver logs RUN --follow
   bin/deliver status RUN
   ```

3. Look at the result in the `repo/` folder of the run, then publish it:

   ```sh
   bin/deliver resume RUN --publish
   bin/deliver wait RUN
   ```

   `start --publish` does steps 2 and 3 in one.

4. Ask for a change, from a file or from the review comments on the pull request:

   ```sh
   bin/deliver revise RUN --feedback notes.md
   bin/deliver revise RUN --from-pr
   ```

5. Merge the pull request yourself. `deliver` never does.

## From an orchestrator

Give the agent the skill [`drive-deliver`](../.agents/skills/drive-deliver/SKILL.md). It is one file that stands alone. Link it into the folder where the agent looks for skills, for example:

```sh
ln -s "$PWD/.agents/skills/drive-deliver" ~/.claude/skills/drive-deliver   # Claude Code
ln -s "$PWD/.agents/skills/drive-deliver" ~/.agents/skills/drive-deliver   # Codex
```

The agent must also find the program, so put `bin/` on its `PATH` or tell it the path. In short, the skill says:

1. Call `start` with a `--key` that names the work, for example the ID of a ticket. After any doubt, call it again: the same key finds the same run.
2. Call `wait`, or ask `status` from time to time. If `wait` is cut off, call it again.
3. Read `outcome`, and choose from `next`:

   | `next` has | Do |
   | --- | --- |
   | `resume` | Remove the cause in `reason` if there is one, then `resume` |
   | `revise` | Give feedback that says what must be different, or answer the question in `reason` |
   | both | `resume` if the cause was outside the change, such as a flaky check; otherwise `revise` |
   | nothing | Tell a person |

4. Set your own limits: how many runs at the same time, how long a run may take (`cancel`), and how often you revise before you ask a person. `deliver` has none of them.

An outcome such as `check-failed` is not a failed command. Read `outcome`, not the exit code.

## Use a bot account

Set `GH_TOKEN` to a token of the bot. Pushes go over HTTPS with the same identity, so the bot needs no SSH key. Set `user.name` and `user.email` in git's configuration for the author of the commits. GitHub does not let people approve a pull request that they opened, so a bot also keeps your own approval possible.

## Remove old workspaces

Each run keeps a full clone. `prune` removes the clones that nobody needs, and keeps the record of each run, so that the same key still finds it:

```sh
bin/deliver prune --dry-run
bin/deliver prune --older-than 7d
```

A workspace goes as soon as its pull request is merged or closed. A run without a pull request keeps it for 7 days after the last work. An open pull request always keeps it.

To do this every day, link the program and install the timer from a checkout:

```sh
make build
mkdir -p ~/.local/bin ~/.config/systemd/user
ln -s "$PWD/bin/deliver" ~/.local/bin/deliver
cp systemd/deliver-prune.* ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now deliver-prune.timer
systemctl --user start deliver-prune.service && journalctl --user -u deliver-prune.service
```

The service needs `gh` on the `PATH` of your user services (`systemctl --user show-environment`). On a machine where nobody stays logged in, also run `loginctl enable-linger`. The unit fails if a pull request could not be checked.

## If something is wrong

| What you see | What it means |
| --- | --- |
| `setup-failed` with a label name | Create the label in the repository, or choose another one with `--ready-label` |
| `setup-failed` with mise | A tool that the repository pins is missing; run `mise install` in a checkout of it |
| `base-broken` | The check fails without any change. Repair the base branch, or see whether the check needs a credential: it has none |
| `interrupted` again after `resume` | Often a lost login of Claude Code or Codex. Read `deliver logs RUN` |
| `pruned` in the status | The workspace is gone. If the work is still needed, start it with a new key |
| `pr-moved` | Somebody pushed to the branch. The pull request is theirs now |
