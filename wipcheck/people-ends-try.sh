#!/usr/bin/env bash
# people-ends-try.sh 'VETTED PACKAGES' 'TESTED PACKAGES' [RUN]: compile errors and failed tests alone
set -uo pipefail
export GOMAXPROCS=12
go -C packages/envoy vet -tags testhooks $1 2>&1 | grep -v '^#' | head -120; printf 'ENDS_TRY_VET_EXIT %d\n' "${PIPESTATUS[0]}"
[ -n "${2:-}" ] || exit 0
go -C packages/envoy test -tags testhooks -count=1 -timeout 12m -p 3 -run "${3:-.}" $2 2>&1 | grep -vE ' INFO | WARN | ERROR |^=== |^\s*--- (PASS|SKIP)|^\{"'
rc=${PIPESTATUS[0]}; printf 'ENDS_TRY_TEST_EXIT %d\n' "$rc"; exit "$rc"
