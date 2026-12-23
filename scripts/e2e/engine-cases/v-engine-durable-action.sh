#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 0 ]]; then
  printf 'Usage: engine-cases.sh v-engine-durable-action\n' >&2
  exit 2
fi
# shellcheck source-path=SCRIPTDIR/.. source=lib/engine-go-proof.sh
. "$(dirname "$0")/../lib/engine-go-proof.sh"
engine_go_proof "$0" v-engine-durable-action TestBootAdoptsAnUnreceiptedEngineLaunchBeforeOrphanReaping TestEngineLaunchBindsStartingBeforeReady TestFirstRequestedTurnWaitsForReceiptAndUsesEnvoy
