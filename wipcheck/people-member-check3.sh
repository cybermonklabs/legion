#!/usr/bin/env bash
# people-member-check3.sh: the two faults of the member kind that did not compile before, and the package
set -uo pipefail
go -C packages/envoy test -tags testhooks -count=1 ./internal/cipher/projectaccess; printf 'MEMBER_TESTS_EXIT %d\n' "$?"
bash wipcheck/why.sh nats-people-{unanswered-is-limited,workspace-local-part-unread}.patch 2>&1 | grep -E '^(WHY|PASS|FAIL|UNKNOWN|SKIPPED|airlock-mutants)' | cut -c1-400; printf 'MEMBER_FAULTS_EXIT %d\n' "${PIPESTATUS[0]}"
