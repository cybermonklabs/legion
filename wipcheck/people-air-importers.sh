#!/usr/bin/env bash
# people-air-importers.sh PACKAGE...: the tests of the packages that import the airlock's proxy
set -uo pipefail
export GOMAXPROCS=8
printf 'AIR_IMPORTERS_HEAD %s\n' "$(git rev-parse HEAD)"
bad=0
for p in "$@"; do
  out=$(mktemp)
  go -C packages/envoy test -tags testhooks -count=1 -timeout 40m "$p" >"$out" 2>&1
  rc=$?
  printf 'AIR_IMPORTER %s EXIT %d\n' "$p" "$rc"
  [ "$rc" = 0 ] || bad=1
  grep -E '^(ok|FAIL|panic|\?)|^ *--- FAIL|_test\.go:[0-9]+: |fatal error' "$out" | cut -c1-500 | tail -n 25
done
printf 'AIR_IMPORTERS_EXIT %d\n' "$bad"; exit "$bad"
