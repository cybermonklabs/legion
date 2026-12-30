#!/usr/bin/env bash
# people-revd-test.sh RUN PACKAGE...: vet in both modes and the named tests of packages of packages/envoy, whole output but the ordinary log lines
set -uo pipefail
export GOMAXPROCS=8
run=$1; shift
go -C packages/envoy vet "$@"; printf 'REVD_VET_EXIT %d\n' $?
go -C packages/envoy vet -tags testhooks "$@"; printf 'REVD_VET_HOOKS_EXIT %d\n' $?
go -C packages/envoy test -tags testhooks -count=1 -timeout 10m -v -run "$run" "$@" 2>&1 | grep -vE ' INFO | WARN |"level":"(INFO|WARN)"|^=== |^\s*--- SKIP' | cut -c1-600
rc=${PIPESTATUS[0]}; printf 'REVD_TEST_EXIT %d\n' "$rc"; exit "$rc"
