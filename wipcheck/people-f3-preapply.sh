#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy test -tags testhooks -count=1 -v -run '^TestAPreApplyAnswerIsCutAcrossTheFirstLook$' ./cmd/cipherd
rc=$?
printf 'F3_PREAPPLY_TEST_EXIT %d\n' "$rc"
[ "$rc" = 0 ] || exit "$rc"
bash wipcheck/why.sh nats-people-resolution-cuts-kept-project nats-people-unknown-list-is-unconditional-loss nats-cut-preapply-finishes-first-look
rc=$?
printf 'F3_PREAPPLY_CONTROL_EXIT %d\n' "$rc"
exit "$rc"
