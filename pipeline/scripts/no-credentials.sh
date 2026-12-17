#!/usr/bin/env bash
# Run a command without this machine's GitHub credentials.
#
# Every agent, and every `make` check (which runs code an agent just wrote),
# goes through here. Only publish.sh runs with the real environment, so the
# publish step is the only ordinary route to a push or a PR.
#
# This stops accidents and eager agents. It is not a sandbox: a process running
# as you can still read ~/.ssh and similar if it sets out to.
set -euo pipefail

unset GITHUB_TOKEN GH_ENTERPRISE_TOKEN GITHUB_ENTERPRISE_TOKEN SSH_AUTH_SOCK SSH_ASKPASS

# gh reads its token from the system keyring even when GH_CONFIG_DIR is empty.
# GH_TOKEN takes priority over the keyring, so a dummy value shuts that off, and
# the dead D-Bus address covers a process that unsets GH_TOKEN.
export GH_TOKEN=blocked-by-pipeline
export DBUS_SESSION_BUS_ADDRESS=unix:path=/nonexistent

export GIT_TERMINAL_PROMPT=0 GIT_ASKPASS=/bin/false GIT_SSH_COMMAND=/bin/false
# An empty helper resets the list inherited from ~/.gitconfig.
export GIT_CONFIG_COUNT=2
export GIT_CONFIG_KEY_0=credential.helper GIT_CONFIG_VALUE_0=
export GIT_CONFIG_KEY_1=credential.https://github.com.helper GIT_CONFIG_VALUE_1=

exec "$@"
