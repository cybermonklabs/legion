#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=subreaper.sh
. "$root/scripts/e2e/lib/subreaper.sh"

case_name=$1
shift
control=''
while [[ $# -gt 0 ]]; do
  case "$1" in
    --source)
      [[ $# -ge 2 && -d $2/packages/daemon ]] || { echo 'UNKNOWN: the source does not provide legion engine view' >&2; exit 3; }
      root=$(cd "$2" && pwd -P)
      shift 2 ;;
    --control)
      [[ $# -ge 2 ]] || exit 2
      control=$2
      shift 2 ;;
    *) printf 'Unknown case option: %s\n' "$1" >&2; exit 2 ;;
  esac
done
if [[ ! -f $root/packages/daemon/cmd/legion/engine_view.go ]]; then
  echo 'UNKNOWN: the source does not provide legion engine view' >&2
  exit 3
fi
if [[ ! -f $root/packages/daemon/internal/daemon/rig_e6_daemon_live_test.go ]]; then
  printf 'UNKNOWN: the source does not provide the %s daemon case\n' "$case_name" >&2
  exit 3
fi
case "$case_name:$control" in
  *:) live_rig_engine_omission='' ;;
  v-engine-replay:skip-snapshot-after-gap) live_rig_engine_omission='FAIL: after a dropped stop,' ;;
  v-engine-replay:omit-retained-publication) live_rig_engine_omission='FAIL: the committed authority fact lost its retained publication' ;;
  v-engine-run-epoch:skip-receipt-epoch) live_rig_engine_omission='FAIL: the late receipt of ' ;;
  backlog-return:park-old-cursor) live_rig_engine_omission='FAIL: returned task ' ;;
  v-engine-request-answer:skip-request-ledger) live_rig_engine_omission='FAIL: Dispatch recorded ' ;;
  v-engine-request-answer:omit-status-answer) live_rig_engine_omission='FAIL: the requester could not recover its status answer' ;;
  *) printf 'Unknown control for %s: %s\n' "$case_name" "$control" >&2; exit 2 ;;
esac

# shellcheck source-path=SCRIPTDIR source=live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"
export LEGION_E2E_REPO_ROOT="$root" LEGION_E2E_ENGINEFAULT=1 LEGION_E2E_RIG_LEAVE_OUT="$control"
live_rig_engine_case=yes
live_rig_dispatch_case=$case_name
live_rig_proof "daemon engine $case_name" "$case_name" "^TestEngineContract$/^$case_name\$" "${ENGINE_CASE_EVIDENCE_DIR:-}"
