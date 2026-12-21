#!/usr/bin/env bash
# Prove a queued first-message start rechecks a task that left while the project is paused.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"
if [ "$#" -ne 0 ]; then
  echo 'usage: first-message-revalidate.sh' >&2
  exit 2
fi
live_rig_proof 'first message revalidation' first-message-revalidate '^TestATaskThatLeftCannotTakeAFirstMessageQueuedDuringPause$' \
  "${FIRST_MESSAGE_REVALIDATE_EVIDENCE_DIR:-}" pass standin
