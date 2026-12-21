#!/usr/bin/env bash
# Prove a kept message does not start a future role of an already stopped task.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"
if [ "$#" -ne 0 ]; then
  echo 'usage: first-message-stopped.sh' >&2
  exit 2
fi
live_rig_proof 'first message after a task left' first-message-stopped '^TestATaskThatLeftCannotTakeAFirstMessage$' \
  "${FIRST_MESSAGE_STOPPED_EVIDENCE_DIR:-}" pass standin
