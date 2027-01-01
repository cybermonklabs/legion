#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy test -tags testhooks -count=1 -v -run '^TestLossResolutionUsesAdmittedAuthority$' ./internal/login/people
rc=$?
printf 'F3_STEP1_TEST_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
bash wipcheck/why.sh nats-people-resolution-omits-member nats-people-resolution-trusts-unknown-list nats-people-resolution-first-session-only nats-people-resolution-ignores-old-path nats-people-resolution-cuts-kept-project
rc=$?
printf 'F3_STEP1_CONTROLS_EXIT %d\n' "$rc"
exit "$rc"
