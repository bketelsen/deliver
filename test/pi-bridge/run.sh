#!/usr/bin/env bash
# Step A of the Pi evaluation: run pi-acp through the existing acp-runner
# against a fake endpoint, with no network.
#
#   test/pi-bridge/run.sh            run the scenarios
#   test/pi-bridge/run.sh --record   also rewrite the sanitized traces in traces/
#
# It installs the pinned pi-acp and pi into test/pi-bridge/node_modules (the
# only step that uses the network, before the namespace starts), then runs the
# tests inside a new network namespace that has only a loopback interface.
# `make ci` does not run this; it checks the recorded traces (trace_test.go).
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$here/../.." && pwd)

if [ ! -x "$root/pipeline/node_modules/.bin/acp-runner" ]; then
  echo "FAIL: acp-runner is not installed; run: make setup" >&2
  exit 1
fi
if [ ! "$here/node_modules/.package-lock.json" -nt "$here/package-lock.json" ]; then
  npm ci --prefix "$here" --no-audit --no-fund --ignore-scripts
  touch "$here/node_modules/.package-lock.json"
fi
if ! command -v unshare >/dev/null 2>&1 || ! command -v ip >/dev/null 2>&1; then
  echo "FAIL: the evaluation needs unshare and ip (util-linux, iproute2) to cut the network" >&2
  exit 1
fi

record=0
if [ "${1:-}" = "--record" ]; then record=1; fi

cd "$root"
exec unshare --user --map-root-user --net -- sh -c '
  ip link set lo up
  PI_BRIDGE_RECORD="$1" exec node --test --test-concurrency=1 test/pi-bridge/pi-bridge.test.mjs
' sh "$record"
