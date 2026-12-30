#!/usr/bin/env bash
# people-nohub-try.sh RUN PACKAGE...: vet of the named packages and their tests that match RUN, each with the lines of its failure
set -uo pipefail
export GOMAXPROCS=8
run=$1; shift
printf 'NOHUB_HEAD %s\n' "$(git rev-parse HEAD)"
bad=0
report() { printf 'NOHUB_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
go -C packages/envoy vet -tags testhooks "$@"; report VET $?
go -C packages/envoy test -tags testhooks -count=1 -timeout 20m -v -run "$run" "$@" 2>&1 | grep -E '^\s*--- |_test\.go:[0-9]+: |^\s+Error|BROKER_NATS|^ok|^FAIL|^panic|broker: fatal' | cut -c1-600; report TEST "${PIPESTATUS[0]}"
printf 'NOHUB_TRY_EXIT %d\n' "$bad"; exit "$bad"
