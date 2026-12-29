#!/usr/bin/env bash


set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
command -v git >/dev/null || {
  echo "FAIL setup: git is not on PATH; the daemon's boot refuses to start without it" >&2
  exit 1
}
check_jj
if [[ -n "${LEGION_E2E_CASE_RECEIPTS:-}" ]]; then
  export LEGION_TEST_PG_DSN="${LEGION_TEST_PG_DSN:-${DATABASE_URL:-}}"
fi
export LEGION_E2E_REPO_ROOT="$root"
live_daemon_proof 'left issue reads' left-issue-reads TestLeftIssueReadsLive \
  "${LEFT_ISSUE_READS_EVIDENCE_DIR:-}" 30m "${LEFT_ISSUE_READS_DRIVER:-}"
if [[ -n "${LEGION_E2E_CASE_RECEIPTS:-}" ]]; then
  LC_ALL=C awk '/^ok [A-Za-z0-9_][A-Za-z0-9_.+-]* \([0-9]+s\)$/ { print $2 }' \
    "$evidence/proof.log" >>"$LEGION_E2E_CASE_RECEIPTS"
fi
