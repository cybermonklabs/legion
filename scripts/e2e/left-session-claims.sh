#!/usr/bin/env bash


set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"

require_dispatch_cli
live_daemon_proof 'left session claims' left-session-claims TestLeftSessionClaimsLive \
  "${LEFT_SESSION_CLAIMS_EVIDENCE_DIR:-}"
