#!/usr/bin/env bash
# Prove a retained message does not lift an operator or controller suspension.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"
if [ "$#" -gt 1 ]; then
  echo 'usage: first-message-suspension.sh [operator|controller]' >&2
  exit 2
fi
pattern='^TestASuspendedRoleKeepsItsHoldOnAnotherMessage$'
if [ "$#" -eq 1 ]; then
  case $1 in
    operator|controller) pattern="$pattern/^$1\$" ;;
    *) echo 'usage: first-message-suspension.sh [operator|controller]' >&2; exit 2 ;;
  esac
fi
live_rig_proof 'first message suspension' first-message-suspension "$pattern" \
  "${FIRST_MESSAGE_SUSPENSION_EVIDENCE_DIR:-}" pass standin
