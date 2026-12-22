#!/usr/bin/env bash
# Prove a listener report cannot start a role when its message was not kept.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"
if [ "$#" -ne 0 ]; then
  echo 'usage: first-message-unkept.sh' >&2
  exit 2
fi
live_rig_proof 'first message unkept' first-message-unkept '^TestAnUnkeptFirstMessageDoesNotStartARole$' \
  "${FIRST_MESSAGE_UNKEPT_EVIDENCE_DIR:-}" pass standin
