#!/usr/bin/env bash
set -euo pipefail

if (( $# > 1 )); then
  printf 'Usage: %s [approval|missed-notice|lost-reply]\n' "$0" >&2
  exit 2
fi
mode=${1:-approval}
case "$mode" in
  approval) test_name=TestATaskWorkerIsToldANewApprovalLive ;;
  missed-notice) test_name=TestATaskWorkerCatchesUpAfterAMissedNoticeLive ;;
  lost-reply) test_name=TestATaskWorkerCatchesUpAfterALostNoticeReplyLive ;;
  *)
    printf 'Usage: %s [approval|missed-notice|lost-reply]\n' "$0" >&2
    exit 2
    ;;
esac

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
require_dispatch_cli
live_daemon_proof 'task worker news' task-worker-news "$test_name" \
  "${TASK_WORKER_NEWS_EVIDENCE_DIR:-}"
