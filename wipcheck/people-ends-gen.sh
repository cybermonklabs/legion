#!/usr/bin/env bash
# people-ends-gen.sh: the refusals that the reference generator reads, as a diff of its stored file, and the generator's tests
set -uo pipefail
export GOMAXPROCS=8
f=packages/envoy/cmd/cipher-refgen/testdata/refusals.json
out=$(mktemp)
go -C packages/envoy run ./cmd/cipher-refgen --refusals "$PWD" > "$out"; printf 'ENDS_REFGEN_EXIT %d\n' $?
[ -s "$out" ] && cp "$out" "$f"
git diff -- "$f"
go -C packages/envoy test -tags testhooks -count=1 ./cmd/cipher-refgen 2>&1 | cut -c1-900; printf 'ENDS_REFGEN_TEST_EXIT %d\n' "${PIPESTATUS[0]}"
