#!/usr/bin/env bash
# people-hub-reason.sh: vet of cmd/cipherd in both build modes, and the test of the cut connections with the rows on the hub's reason, once and four times
set -uo pipefail
export GOMAXPROCS=8
bad=0
report() { printf 'REASON_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
show() { grep -E '^\s*--- |^(ok|FAIL|panic|#)|_test\.go:[0-9]+: ' "$1" | grep -vE '> (CONNECT|GET|POST|PUT)|< ' | cut -c1-500 | tail -60; }
printf 'REASON_HEAD %s\n' "$(git rev-parse HEAD)"
go -C packages/envoy vet ./cmd/cipherd/; report VET_none $?
go -C packages/envoy vet -tags testhooks ./cmd/cipherd/; report VET_testhooks $?
o=$(mktemp)
go -C packages/envoy test -tags testhooks -count=1 -v -timeout 3m -run '^TestTheConnectionsOfAnEndedRightAreCutWithinTenSeconds$' ./cmd/cipherd/ > "$o" 2>&1; rc=$?; show "$o"; report FIRST "$rc"
if [ "$rc" = 0 ]; then
  go -C packages/envoy test -tags testhooks -count=4 -timeout 8m -run '^TestTheConnectionsOfAnEndedRightAreCutWithinTenSeconds$' ./cmd/cipherd/ > "$o" 2>&1; rc=$?; show "$o" | tail -12; report FOUR "$rc"
fi
printf 'REASON_EXIT %d\n' "$bad"; exit "$bad"
