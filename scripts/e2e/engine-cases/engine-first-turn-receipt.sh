#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 0 ]]; then
  printf 'Usage: engine-cases.sh engine-first-turn-receipt\n' >&2
  exit 2
fi
# shellcheck source-path=SCRIPTDIR/.. source=lib/engine-go-proof.sh
. "$(dirname "$0")/../lib/engine-go-proof.sh"
engine_go_proof "$0" engine-first-turn-receipt TestEngineLaunchBindsStartingBeforeReady TestFirstRequestedTurnWaitsForReceiptAndUsesEnvoy
