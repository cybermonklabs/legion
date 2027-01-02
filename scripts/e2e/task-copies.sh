#!/usr/bin/env bash


set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
case "${TASK_COPIES_CONTROL:-}" in
  '' | rows-deleted | working-copy-drops-branch | no-needs | starts-unrecorded | no-repair | lasts-unrecorded | implementer-gone | calls-unread) ;;
  *)
    echo "FAIL prerequisites: TASK_COPIES_CONTROL is \"$TASK_COPIES_CONTROL\"; the controls are rows-deleted, working-copy-drops-branch, no-needs, starts-unrecorded, no-repair, lasts-unrecorded, implementer-gone and calls-unread" >&2
    exit 2
    ;;
esac
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_select "$@"
live_daemon_proof 'task copies' task-copies TestTaskCopiesLive "${TASK_COPIES_EVIDENCE_DIR:-}"
