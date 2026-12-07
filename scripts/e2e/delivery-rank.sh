#!/usr/bin/env bash
# Prove Dispatch's delivery rank and the daemon's admission line on isolated PostgreSQL databases and JetStream.
# See scripts/e2e/README.md for prerequisites, evidence and step selection.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
export DELIVERY_RANK_BASE_COMMIT=''
if [ "$#" -ne 0 ]; then
  if [ "$#" -ne 2 ] || [ "$1" != --base-commit ] || [ -z "$2" ]; then
    echo 'FAIL prerequisites: usage: delivery-rank.sh [--base-commit <rev>]' >&2
    echo 'delivery rank e2e: FAIL at prerequisites' >&2
    exit 2
  fi
  export DELIVERY_RANK_BASE_COMMIT="$2"
fi
export GOMAXPROCS=2
export GOFLAGS="${GOFLAGS:+$GOFLAGS }-p=1"
# The driver's deadline: the whole proof ran its driver for 1129 s (19 min) on a Legion issue pod
# with a warm Go build cache, of which the releases before this change and the pre-reader base built
# for about 7 min; a cold cache builds all of them, Dispatch four times among them, and the
# two-build test's binary. The README's "delivery-rank.sh" section holds the measurement.
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'delivery rank' delivery-rank TestDeliveryRankLive "${DELIVERY_RANK_EVIDENCE_DIR:-}" 45m
