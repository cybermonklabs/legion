#!/usr/bin/env bash
# third-round.sh runs dispatch://INFRA-6331's c-third-round and its negative controls:
#
#   bash scripts/e2e/third-round.sh
#   bash scripts/e2e/third-round.sh --control <no-revised-plan|fourth-round>
#
# TestTheTeamFinishesTheWorkAfterTheThirdSendBackLive drives three review rounds through the
# daemon, then reads the revised plan, the planner/tester agreement on Envoy, the next approved
# head, and the implementer/tester/reviewer joint work. The roles are daemon-launched rebuilt roles;
# their first three rounds use the stand-in to set up the record, then the same sessions use the
# model gateway for the behavior under check. With no model key, check rehearses on the stand-in.
# Controls use the stand-in throughout and must fail at:
#   no-revised-plan  FAIL the-planner-and-the-tester-agree-a-revised-plan-on-envoy at revised-plan
#   fourth-round     FAIL the-work-finishes-without-a-fourth-round at no-fourth-round
#
# Inputs: LEGION_OMP_PATH, LEGION_TEST_PG_DSN and, for the real check, the model gateway's
# LEGION_E2E_MODEL_BASE_URL and LEGION_E2E_MODEL_KEY_COMMAND or LEGION_E2E_MODEL_KEY_FILE.
# THIRD_ROUND_PREBUILT (or LIVE_RIG_PREBUILT) names the build kit; THIRD_ROUND_EVIDENCE_DIR
# names the evidence directory. LIVE_RIG_TEST_TIMEOUT defaults to 240m for this driver.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/scratch-world.sh
. "$root/scripts/e2e/lib/scratch-world.sh"
sw_name=third-round
sw_var=THIRD_ROUND
sw_pattern=TestTheTeamFinishesTheWorkAfterTheThirdSendBackLive
sw_timeout=${LIVE_RIG_TEST_TIMEOUT:-240m}
declare -A sw_arms=(
  [no-revised-plan]='FAIL the-planner-and-the-tester-agree-a-revised-plan-on-envoy at revised-plan'
  [fourth-round]='FAIL the-work-finishes-without-a-fourth-round at no-fourth-round'
)
sw_daemon=''
sw_reader=''
scratch_world_main "$@"
