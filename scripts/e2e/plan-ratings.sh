#!/usr/bin/env bash


set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=lib/docker-call.sh
. "$root/scripts/e2e/lib/docker-call.sh"
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$(realpath -e -- "$(dirname -- "${BASH_SOURCE[0]}")")"/lib/live-daemon-proof.sh
require_dispatch_cli
live_daemon_proof 'plan ratings' plan-ratings TestPlanRatingsLive "${PLAN_RATINGS_EVIDENCE_DIR:-}"
