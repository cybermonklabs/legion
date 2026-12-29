#!/usr/bin/env bash
set -euo pipefail
# shellcheck source-path=SCRIPTDIR source=lib/subreaper.sh
. "$(dirname "$0")/lib/subreaper.sh"

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"

model=standin
if [ "$#" -eq 1 ] && [ "$1" = --preflight ]; then
  test_pattern='^TestHandoffReportFirstImplementerLive$'
elif [ "$#" -eq 1 ] && [ "$1" = --baseline ]; then
  test_pattern='^TestHandoffReportNeedsDaemonOnBaselineLive$'
elif [ "$#" -eq 1 ] && [ "$1" = --gateway ]; then
  test_pattern='^TestGatewayHandoffReportSurvivesDaemonOutageLive$'
  model=gateway
else
  test_pattern=$(live_rig_subtest_pattern handoff-report-outage.sh '^TestHandoffReportSurvivesDaemonOutageLive$' \
    outage returned-report late-binding-in-reused-session in-flight-report-wins-relaunch -- "$@")
fi
live_rig_proof 'handoff report outage' handoff-report-outage "$test_pattern" '' pass "$model"
