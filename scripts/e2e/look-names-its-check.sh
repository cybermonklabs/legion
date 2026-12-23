#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
command -v bun >/dev/null || { echo 'FAIL prerequisites: bun is not on PATH' >&2; exit 1; }
[ -d "$root/node_modules" ] || { echo 'FAIL prerequisites: run bun install at the checkout root' >&2; exit 1; }
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'a look names its check' look-names-its-check TestLookNamesItsCheckLive "${LOOK_NAMES_ITS_CHECK_EVIDENCE_DIR:-}"
