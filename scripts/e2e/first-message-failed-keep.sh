#!/usr/bin/env bash
# Prove a refused kept-lane write cannot start a future role.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"
if [ "$#" -gt 1 ]; then
  echo 'usage: first-message-failed-keep.sh [denied|permitted]' >&2
  exit 2
fi
pattern='^TestAFailedKeepDoesNotStartARole$'
if [ "$#" -eq 1 ]; then
  case $1 in
    denied|permitted) pattern="$pattern/^$1\$" ;;
    *) echo 'usage: first-message-failed-keep.sh [denied|permitted]' >&2; exit 2 ;;
  esac
fi
live_rig_proof 'first message failed keep' first-message-failed-keep "$pattern" \
  "${FIRST_MESSAGE_FAILED_KEEP_EVIDENCE_DIR:-}" pass standin
