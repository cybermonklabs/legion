#!/usr/bin/env bash
# people-callers-wide.sh: the whole suite of cmd/cipherd, and the census integration in its own build mode
set -uo pipefail
export GOMAXPROCS=16
go -C packages/envoy vet -tags censusautomation ./infra/census/integration; r0=$?; printf 'CALLERS_CENSUS_VET_EXIT %d\n' "$r0"
go -C packages/envoy test -tags censusautomation -count=1 -timeout 15m -v -run 'TestStartConsumesVerifiedHoldHandler|TestTheRouteRefusesAReaderTokenMintedWithoutItsEmail' ./infra/census/integration 2>&1 | grep -E '^\s*--- |^(ok|FAIL|panic)|_test\.go:' | cut -c1-500; r1=${PIPESTATUS[0]}; printf 'CALLERS_CENSUS_TEST_EXIT %d\n' "$r1"
go -C packages/envoy test -tags testhooks -count=1 -timeout 45m ./cmd/cipherd 2>&1 | grep -vE ' INFO | WARN |^=== |^\s*--- (PASS|SKIP)' | cut -c1-600; r2=${PIPESTATUS[0]}; printf 'CALLERS_CIPHERD_TEST_EXIT %d\n' "$r2"
[ "$r0$r1$r2" = 000 ]
