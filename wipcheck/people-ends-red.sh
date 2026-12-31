#!/usr/bin/env bash
# people-ends-red.sh PACKAGE [RUN]: the tests of one package of packages/envoy, whole output but the passes
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy vet -tags testhooks "$1"; printf 'ENDS_VET_EXIT %d\n' $?
go -C packages/envoy test -tags testhooks -count=1 -timeout 4m -run "${2:-.}" "$1" 2>&1 | grep -vE ' INFO | WARN |^=== |^\s*--- (PASS|SKIP)'
rc=${PIPESTATUS[0]}; printf 'ENDS_RED_EXIT %d\n' "$rc"; exit "$rc"
