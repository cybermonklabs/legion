#!/usr/bin/env bash
# people-quiet-check.sh 'TESTED PACKAGES' [FAULT...]: vet of the whole module in both build modes and with the tag of the tests' time, the tests, QUIET_NAMED in QUIET_NAMED_IN, and the named faults
set -uo pipefail
export GOMAXPROCS=8
tested=$1; shift
printf 'QUIET_HEAD %s\n' "$(git rev-parse HEAD)"
drop=' INFO | WARN |^=== |: > (POST|GET|CONNECT|PUT) |^ *(< |nats |[0-9]+ )'
bad=0; git cat-file -e f6c7bb2859f81f891d4209bfe5842c6e2fa7d580 2>/dev/null || git fetch -q --depth=1 origin f6c7bb2859f81f891d4209bfe5842c6e2fa7d580; printf "QUIET_BASE %d\n" $?
report() { printf 'QUIET_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
if [ -z "${QUIET_NO_VET:-}" ]; then
  go -C packages/envoy vet ./... 2>&1 | grep -v '^#'; report VET_none "${PIPESTATUS[0]}"
  go -C packages/envoy vet -tags testhooks ./... 2>&1 | grep -v '^#'; report VET_testhooks "${PIPESTATUS[0]}"
  go -C packages/envoy vet -tags testhooks,cipher_test_time_unit ./cmd/cipherd ./internal/cipher/store ./internal/cipher/logindb 2>&1 | grep -v '^#'; report VET_unit "${PIPESTATUS[0]}"
fi
[ -z "$tested" ] || { go -C packages/envoy test -tags testhooks -count=1 -p 4 -timeout 25m $tested 2>&1 | grep -vE ' INFO | WARN |^\s*$|^=== |^\s*--- PASS|^PASS$'; report TEST "${PIPESTATUS[0]}"; }
[ -z "${QUIET_NAMED:-}" ] || { go -C packages/envoy test -tags testhooks -count="${QUIET_COUNT:-1}" -v -timeout 25m -run "$QUIET_NAMED" $QUIET_NAMED_IN 2>&1 | grep -vE "$drop"; report NAMED "${PIPESTATUS[0]}"; }
[ $# = 0 ] || { bash wipcheck/people-quiet-why.sh "$@"; report FAULTS $?; }
printf 'QUIET_RUN_EXIT %d\n' "$bad"; exit "$bad"
