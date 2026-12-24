#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 0 ]]; then
  printf 'Usage: engine-cases.sh engine-launch-receipt-recovery\n' >&2
  exit 2
fi
# shellcheck source-path=SCRIPTDIR/.. source=lib/engine-go-proof.sh
. "$(dirname "$0")/../lib/engine-go-proof.sh"
engine_go_proof "$0" engine-launch-receipt-recovery TestBootAdoptsAnUnreceiptedEngineLaunchBeforeOrphanReaping TestEngineLaunchBindsStartingBeforeReady TestFirstRequestedTurnWaitsForReceiptAndUsesEnvoy
