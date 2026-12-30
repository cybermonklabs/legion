#!/usr/bin/env bash
# people-callers-new.sh RUN PACKAGE...: vet and the named tests of some packages of packages/envoy, whole output but the passes
set -uo pipefail
export GOMAXPROCS=16
run=$1; shift
go -C packages/envoy vet -tags testhooks "$@"; printf 'CALLERS_VET_EXIT %d\n' $?
go -C packages/envoy test -tags testhooks -count=1 -timeout 8m -v -run "$run" "$@" 2>&1 | grep -vE ' INFO | WARN |^=== |^\s*--- SKIP' | cut -c1-600
rc=${PIPESTATUS[0]}; printf 'CALLERS_NEW_EXIT %d\n' "$rc"; exit "$rc"
