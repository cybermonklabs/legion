#!/usr/bin/env bash
# people-callers-refs.sh: writes the broker's list of refusals and Dispatch's OpenAPI entries with the repository's own generators, prints the difference as a patch between two marks, and runs the tests that read them
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy run ./cmd/cipher-refgen --refusals ../.. >/tmp/refusals.json; rc=$?
[ "$rc" = 0 ] && cp /tmp/refusals.json packages/envoy/cmd/cipher-refgen/testdata/refusals.json
printf 'CALLERS_REFUSALS_EXIT %d\n' "$rc"
(cd packages/envoy && go run ./cmd/dispatch openapi); printf 'CALLERS_OPENAPI_EXIT %d\n' $?
echo CALLERS_PATCH_BEGIN; git diff -- packages/envoy/cmd/cipher-refgen/testdata packages/contracts/schemas | gzip -9 | base64 -w 200; echo CALLERS_PATCH_END
(cd packages/envoy && go run ./cmd/dispatch openapi --check); printf 'CALLERS_OPENAPI_CHECK_EXIT %d\n' $?
go -C packages/envoy vet -tags testhooks ./internal/dispatch/api/... ./cmd/cipher-refgen; printf 'CALLERS_REFS_VET_EXIT %d\n' $?
go -C packages/envoy test -tags testhooks -count=1 -timeout 15m ./cmd/cipher-refgen ./internal/dispatch/api/apicode 2>&1 | grep -vE ' INFO | WARN ' | cut -c1-600; r1=${PIPESTATUS[0]}
go -C packages/envoy test -tags testhooks -count=1 -timeout 15m -v -run 'Broker|OpenAPI|Refusal|Credential' ./internal/dispatch/api ./cmd/dispatch 2>&1 | grep -E '^(---|ok|FAIL|panic)|--- FAIL|_test\.go:' | grep -v 'storetest: \|and answer_id on every 4xx refusal' | cut -c1-500; r2=${PIPESTATUS[0]}
printf 'CALLERS_REFS_TEST_EXIT %d %d\n' "$r1" "$r2"
[ "$r1$r2" = 00 ]
