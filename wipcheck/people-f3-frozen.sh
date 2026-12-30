#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy test -tags testhooks -count=1 -v -run '^TestFrozenLossAdmitsTheSameRequestedList$' ./cmd/cipherd
rc=$?
printf 'F3_FROZEN_TEST_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
bash wipcheck/why.sh nats-people-renewal-waits-for-cut nats-people-renewal-compares-retained-only
rc=$?
printf 'F3_FROZEN_CONTROLS_EXIT %d\n' "$rc"
exit "$rc"
