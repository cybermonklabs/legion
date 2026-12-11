#!/usr/bin/env bash
# Prove a first-message start is refused when its role is removed before or after enqueue.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"
if [ "$#" -gt 1 ]; then
  echo 'usage: first-message-removed.sh [before|after]' >&2
  exit 2
fi
pattern='^TestARemovedRoleCannotTakeAFirstMessage$'
if [ "$#" -eq 1 ]; then
  case $1 in
    before|after) pattern="$pattern/^$1\$" ;;
    *) echo 'usage: first-message-removed.sh [before|after]' >&2; exit 2 ;;
  esac
fi
live_rig_proof 'first message removed role' first-message-removed "$pattern" \
  "${FIRST_MESSAGE_REMOVED_EVIDENCE_DIR:-}" pass standin
