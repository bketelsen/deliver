#!/usr/bin/env bash
# The Codex binary that codex-acp starts (through CODEX_PATH), limited to a
# reviewer's job: read anything, write only handoff/ and /tmp, no network, and
# never ask for more.
#
# "Never ask" matters. acp-runner answers yes to every permission request, and
# codex-acp's built-in modes always ask, even when CODEX_CONFIG says
# approval_policy = never. They follow the policy only for a named profile, and
# they find a profile only if Codex itself starts with it.
set -euo pipefail
handoff=$(jq -n --arg path "$HANDOFF" '$path') # quoted for TOML
exec "$(dirname "$0")/../node_modules/.bin/codex" \
  -c 'approval_policy="never"' \
  -c 'default_permissions="pipeline-review"' \
  -c "permissions.pipeline-review={filesystem={\":root\"=\"read\",\":slash_tmp\"=\"write\",$handoff=\"write\"},network={enabled=false}}" \
  "$@"
