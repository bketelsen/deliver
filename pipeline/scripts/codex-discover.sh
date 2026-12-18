#!/usr/bin/env bash
# The Codex binary of `deliver discover` (through CODEX_PATH). Like
# codex-reviewer.sh it never asks for more and has no network, but it has a
# permission profile of its own, pipeline-discover: read anything, write
# only $HANDOFF and $DISCOVER_SCRATCH, the private folders of one discover.
# Not /tmp, where a local repository or another program's files can be.
# In addition:
#
# - no shell tool, so the agent cannot run code of the repository. It reads
#   the commit only through the MCP server snapshot-mcp.mjs.
# - no project: Codex takes its working directory, an empty folder that the
#   engine makes outside the clone, as the project root, and never looks
#   for one above it. So no AGENTS.md, .codex/config.toml or skill of a
#   project enters the session, even though codex-acp trusts the folder.
# - no project instructions: Codex does not load AGENTS.md or its fallbacks.
# - no list of skills in the instructions, also none of the user's.
# - no web search, hooks, plugins, apps or image viewer.
# - no apply_patch, no code mode, no tool search, no tools that start or
#   talk to other agents, and no request for input from the user: the model
#   catalog $DISCOVER_MODELS of discover-models.sh turns off what the entry
#   of a model turns on, and the flags below the rest.
#
# The engine gives Codex an empty CODEX_HOME of its own, checks that no
# MCP server is configured, and renders the prompt to check that the only
# tools left are those of MCP, before the agent starts (noOtherTools).
#
# Codex refuses an unknown key, so an upgrade that drops one fails closed.
# The engine tests check the profile with the real Codex sandbox, and
# make sandbox checks the prompt.
set -euo pipefail
: "${HANDOFF:?the handoff folder of the discover}" "${DISCOVER_SCRATCH:?the scratch folder of the discover}"
handoff=$(jq -n --arg path "$HANDOFF" '$path') # quoted for TOML
scratch=$(jq -n --arg path "$DISCOVER_SCRATCH" '$path')
[ -f "${DISCOVER_MODELS:-}" ] || { echo "codex-discover.sh: DISCOVER_MODELS must name the model catalog of discover-models.sh" >&2; exit 1; }
models=$(jq -n --arg path "$DISCOVER_MODELS" '$path')
exec "$(dirname "$0")/../node_modules/.bin/codex" \
  -c 'approval_policy="never"' \
  -c 'default_permissions="pipeline-discover"' \
  -c "permissions.pipeline-discover={filesystem={\":root\"=\"read\",$handoff=\"write\",$scratch=\"write\"},network={enabled=false}}" \
  -c 'features.shell_tool=false' \
  -c 'project_doc_max_bytes=0' \
  -c 'project_doc_fallback_filenames=[]' \
  -c 'project_root_markers=[]' \
  -c 'skills.include_instructions=false' \
  -c 'web_search="disabled"' \
  -c 'features.hooks=false' \
  -c 'features.plugins=false' \
  -c 'features.apps=false' \
  -c 'features.view_image=false' \
  -c "model_catalog_json=$models" \
  -c 'features.multi_agent=false' \
  -c 'features.multi_agent_v2=false' \
  -c 'features.sleep_tool=false' \
  -c 'tools.experimental_request_user_input.enabled=false' \
  "$@"
