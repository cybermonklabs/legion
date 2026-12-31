#!/usr/bin/env bash
# people-air-proxy.sh [RUN]: the airlock's proxy package, whole or the tests of RUN alone
set -uo pipefail
export GOMAXPROCS=8
printf 'AIR_PROXY_HEAD %s\n' "$(git rev-parse HEAD)"
out=$(mktemp)
go -C packages/envoy test -tags testhooks -count=1 -timeout 20m ${1:+-run "$1" -v} ./internal/cipher/proxy >"$out" 2>&1
rc=$?
grep -E '^(ok|FAIL|panic|#)|^ *--- FAIL|_test\.go:[0-9]+: |\.go:[0-9]+:[0-9]+: |fatal error|DATA RACE|^testing:' "$out" | cut -c1-700 | head -n 70
[ -z "${1:-}" ] || grep -E '^ *--- (PASS|SKIP)' "$out" | cut -c1-200 | tail -n 60
printf 'AIR_PROXY_EXIT %d\n' "$rc"
exit "$rc"
