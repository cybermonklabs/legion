#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd -P)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
check=prerequisites
require_dispatch_cli
check_jj
export LEGION_TEST_PG_DSN=${LEGION_TEST_PG_DSN:-${DATABASE_URL:-}}
require_test_pg_dsn go git awk python3
clear_driver_env

evidence=${ISSUE_BRANCH_AFTER_MERGE_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/issue-branch-after-merge.XXXXXXXX")}
mkdir -p "$evidence"
export LEGION_E2E_COMPOSED_EVIDENCE=$evidence ISSUE_BRANCH_AFTER_MERGE_LIVE=1
selector=TestIssueBranchAfterMergeLive
check=next-change-branch-at-base
go -C "$root/packages/daemon" test -tags=e2e,testhooks -count=1 -timeout=20m -v \
  -run "^$selector\$" ./internal/daemon 2>&1 | tee "$evidence/proof.log"
go_tests_passed "$evidence/proof.log" "$selector" || fail "$selector did not pass"
if [[ -n "${LEGION_E2E_CASE_RECEIPTS:-}" ]]; then
  printf '%s\n' "$check" >>"$LEGION_E2E_CASE_RECEIPTS"
fi
printf 'ok %s (evidence: %s)\n' "$check" "$evidence"
