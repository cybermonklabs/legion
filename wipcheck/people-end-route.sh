#!/usr/bin/env bash
# people-end-route.sh: the end call's live test, alone and then beside a load that takes every CPU
set -uo pipefail
go -C packages/envoy test -tags testhooks -c -o /tmp/cipherd.test ./cmd/cipherd || exit 3
one() { go -C packages/envoy test -tags testhooks -count=$2 -timeout 30m -v -run '^TestTheEndCallAnswersOnlyWhenBothAreStored$' ./cmd/cipherd 2>&1 | grep -E '^--- |^ *--- FAIL|^ok|^FAIL|^panic|_test\.go:[0-9]+:|no tests' | grep -v 'POST /v1' | cut -c1-400 | tail -40; printf 'END_%s_EXIT %d\n' $1 "${PIPESTATUS[0]}"; }
one ALONE 3
for _ in $(seq $(( $(nproc) * 3 ))); do (while :; do :; done) & done; one LOADED 8; kill $(jobs -p) 2>/dev/null
[ "${1:-}" = without ] || exit 0
