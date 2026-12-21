#!/usr/bin/env bash
# Throwaway (INFRA-7548 tester): the statement test of be09d149 on the server of 917a2f790a.
set -uo pipefail
root=$(git rev-parse --show-toplevel)
mkdir -p /work/controls
(cd "$root/packages/envoy" && GOWORK=off go test -count=1 -v -timeout 40m -run '^TestNoV2PageStatementReadsAnIssueOutsideItsPage$' ./internal/dispatch/api) > /work/controls/statement-917a.log 2>&1
echo "RUN statement-917a: go test exit $?"
grep -E '^\s*--- (PASS|FAIL)' /work/controls/statement-917a.log | head -20
grep -E 'v2_issue_page_test\.go:[0-9]+: .*(looks up|reads).*where the page holds 0' /work/controls/statement-917a.log | sed -E 's/\(custom plan\)|\(generic plan\)//' | cut -c1-200 | sort -u | head -12
true
