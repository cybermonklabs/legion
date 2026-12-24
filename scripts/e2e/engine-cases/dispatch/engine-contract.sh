#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 1 || ! $1 =~ ^[a-z0-9]+(-[a-z0-9]+)*$ ]]; then
  printf 'Usage: %s CASE\n' "${0##*/}" >&2
  exit 2
fi

root=$(cd "$(dirname "$0")/../../../.." && pwd)
harness_root=$root
# shellcheck source-path=SCRIPTDIR/../.. source=lib/subreaper.sh
. "$root/scripts/e2e/lib/subreaper.sh"
case $1 in
  eligibility|rank|admission-grant|issue-machine|overdue-child-premise|unplanned-custody|protected-delivery|blocker-cutover|blocker-cutover-premature|blocker-cutover-intermediate|blocker-cutover-launch|blocker-cutover-launch-premature|blocker-cutover-launch-intermediate)
    . "$root/scripts/e2e/engine-cases/e7/dispatch.sh"
    e7_dispatch_prepare "$root" "$1"
    ;;
esac
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR/../.. source=lib/live-rig.sh
. "$harness_root/scripts/e2e/lib/live-rig.sh"

live_rig_dispatch_case=$1
if [ "$1" = runtime-token ]; then
  live_rig_allow_case_skip=yes
fi
live_rig_proof "${ENGINE_CASE_LABEL:-engine contract}" engine-contract "^TestEngineContract$/^$1\$" "${ENGINE_CONTRACT_EVIDENCE_DIR:-}"
