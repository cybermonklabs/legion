#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy vet -tags testhooks ./internal/login/people/rights ./internal/login/people
rc=$?
printf 'F4_MEMBER_VET_EXIT %d\n' "$rc"
[[ "$rc" = 0 ]] || exit "$rc"
go -C packages/envoy test -tags testhooks -count=1 -v ./internal/login/people/rights ./internal/login/people
rc=$?
printf 'F4_MEMBER_TEST_EXIT %d\n' "$rc"
[[ "$rc" = 0 ]] || exit "$rc"
bash wipcheck/why.sh nats-people-outsider-is-colleague nats-people-recreation-is-loss nats-people-unknown-is-limited nats-people-unknown-words-hide-loss
rc=$?
printf 'F4_MEMBER_CONTROLS_EXIT %d\n' "$rc"
exit "$rc"
