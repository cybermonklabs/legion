#!/usr/bin/env bash


set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
require_dispatch_cli
live_daemon_proof 'review head relaunch' review-head-relaunch TestReviewHeadRelaunchLive \
  "${REVIEW_HEAD_RELAUNCH_EVIDENCE_DIR:-}"
