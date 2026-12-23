#!/usr/bin/env bash



set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"

if [ $# -gt 0 ]; then
  echo "FAIL setup: unknown argument '$1': this script takes no argument" >&2
  exit 2
fi

live_rig_proof 'message refused rig' message-refused-rig '^TestTheListenersRefusalEndsEveryKindThatPublishesToARoleLive$' "${MESSAGE_REFUSED_RIG_EVIDENCE_DIR:-}" pass standin
