#!/usr/bin/env bash
# people-callers-vet.sh PACKAGE...: vet with testhooks of the named packages of packages/envoy
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy vet -tags testhooks "$@"; rc=$?
printf 'CALLERS_VET_EXIT %d\n' "$rc"; exit "$rc"
