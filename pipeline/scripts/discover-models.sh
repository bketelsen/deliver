#!/usr/bin/env bash
# discover-models.sh OUT writes the model catalog of `deliver discover` to
# OUT: the catalog that ships with the pinned Codex, with every tool that a
# model's entry turns on turned off. codex-discover.sh gives it to Codex as
# model_catalog_json. The entry of a model, not the configuration, decides
# about these tools, and the configuration cannot turn them off:
#
# - apply_patch_tool_type: apply_patch, which edits files.
# - multi_agent_version, multi_agent_tools_in_code_mode: spawn_agent and the
#   other tools that delegate to more agents.
# - tool_mode: code mode, whose tool exec calls every other tool.
# - supports_search_tool: tool_search, which finds tools that the prompt
#   does not list, the agent tools among them.
# - experimental_supported_tools: clock, messages to the user and more.
#
# The engine still renders the prompt with this catalog and refuses any tool
# that is not on its list (noOtherTools), so a new field that adds a tool
# fails closed.
set -euo pipefail
out=${1:?usage: discover-models.sh OUT}
"$(dirname "$0")/../node_modules/.bin/codex" debug models --bundled |
  jq '.models |= map(
        .apply_patch_tool_type = null
      | .multi_agent_version = null
      | .multi_agent_tools_in_code_mode = null
      | .tool_mode = null
      | .supports_search_tool = false
      | .experimental_supported_tools = [])' >"$out"
