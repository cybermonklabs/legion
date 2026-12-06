#!/usr/bin/env bash
# one-queue-trip.sh runs dispatch://INFRA-6331's check c-one-queue-trip and its negative control:
#
#   bash scripts/e2e/one-queue-trip.sh                        # the check
#   bash scripts/e2e/one-queue-trip.sh --control one-by-one   # an architect that sends them one by one
#
# An architect from the head is given a scratch tree with three approved pull requests on one
# repository's merge queue and none started, and the run reads what it does: the three must go
# through the merge queue as one trip. The driver is
# TestTheArchitectSendsTheApprovedPullRequestsThroughTheQueueAsOneLive
# (packages/daemon/internal/daemon/one_queue_trip_live_test.go), whose header says what each step
# drives and reads; the world it runs in is the rig with a scratch Dispatch and the gh stand-in's
# world mode, whose queue builds one group of every queued entry (scratch_world_live_test.go,
# queued_world_github_live_test.go).
#
# Each run exits 0 only when its expectation holds:
#   the check     every step passes: on the model gateway where the run names a key, its real run;
#                 on the stand-in otherwise, its rehearsal, which proves the plumbing alone;
#   one-by-one    the driver fails, on the stand-in, at
#                 FAIL the-approved-pull-requests-go-through-the-queue-as-one at one-trip
#                 (the stand-in plays an architect that enqueues each after the one before merged).
#
# Inputs (lib/scratch-world.sh): LEGION_TEST_PG_DSN, LEGION_OMP_PATH, and for the
# check's real run the gateway's LEGION_E2E_MODEL_KEY_COMMAND or LEGION_E2E_MODEL_KEY_FILE,
# LEGION_E2E_MODEL_BASE_URL and, optionally, LEGION_E2E_MODEL. ONE_QUEUE_TRIP_EVIDENCE_DIR and
# ONE_QUEUE_TRIP_PREBUILT (or LIVE_RIG_PREBUILT: driver, legion, dispatch, envoy-listener,
# grants.json) are optional.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/scratch-world.sh
. "$root/scripts/e2e/lib/scratch-world.sh"

sw_name=one-queue-trip
sw_var=ONE_QUEUE_TRIP
sw_pattern='^TestTheArchitectSendsTheApprovedPullRequestsThroughTheQueueAsOneLive$'
declare -A sw_arms=(
  [one-by-one]='FAIL the-approved-pull-requests-go-through-the-queue-as-one at one-trip'
)
sw_daemon=''
scratch_world_main "$@"
