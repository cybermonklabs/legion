#!/usr/bin/env bash
# Runs TestLeftIssueReadsCountedAtDispatchLive, the acceptance driver of cybermonklabs/legion#10205
# (packages/daemon/internal/daemon/left_issue_reads_dispatch_count_live_test.go), as
# left-issue-reads.sh runs TestLeftIssueReadsLive, with the same inputs; the evidence directory is
# ACC_EVIDENCE_DIR.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
check_jj
export LEGION_E2E_REPO_ROOT="$root"
live_daemon_proof 'left issue reads counted at Dispatch' left-issue-reads-acc TestLeftIssueReadsCountedAtDispatchLive \
  "${ACC_EVIDENCE_DIR:-}" 30m ""
