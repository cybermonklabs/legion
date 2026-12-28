#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=v36-forward-repair-judges-harness.sh
. "$lib/v36-forward-repair-judges-harness.sh"

expect 'the stopped-claim arm converts when all five checks hold' "$(stopped_arm "$five")" convert
for key in notStartedAtBoot workflowBootRestart stopKeptAfterDeliver olderStartNeverRuns newerStartRunsOnce; do
  expect "the stopped-claim arm is the loss when only $key fails" "$(stopped_arm "$(jq -c --arg k "$key" '.[$k] = false' <<<"$five")")" loss
  expect "the stopped-claim headline names the loss when only $key fails" \
    "$(stopped_lost "$(jq -c --arg k "$key" '.[$k] = false' <<<"$five")" | grep -c .)" 1
done
expect 'the stopped-claim headline names nothing when all five hold' "$(stopped_lost "$five")" ''
expect 'the stopped-claim headline names the deliver loss' \
  "$(stopped_lost "$(jq -c '.stopKeptAfterDeliver = false' <<<"$five")")" 'a stopped claim takes new work, or loses its stop, under legion claims deliver'
expect 'the stopped-claim headline names each lost check' \
  "$(stopped_lost "$(jq -c '.notStartedAtBoot = false | .workflowBootRestart = false' <<<"$five")" | grep -o '; ' | grep -c .)" 1

judges_wrong
