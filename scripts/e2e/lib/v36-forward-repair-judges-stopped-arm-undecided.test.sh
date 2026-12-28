#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=v36-forward-repair-judges-harness.sh
. "$lib/v36-forward-repair-judges-harness.sh"

for key in notStartedAtBoot workflowBootRestart stopKeptAfterDeliver olderStartNeverRuns newerStartRunsOnce; do
  expect "the stopped-claim arm is undecided when only $key was not judged" "$(stopped_arm "$(jq -c --arg k "$key" '.[$k] = null' <<<"$five")")" undecided
done

judges_wrong
