#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy test -tags testhooks -count=1 -v -timeout 90s -run '^(TestTheBinaryFollowsDispatchWithTheCutOffAndOnlyWithKeys|TestApplyingDispatchLossStartsTheCutWithoutWaitingForItsTick)$' ./cmd/cipherd
rc=$?
printf 'F4B_COMPOSITION_RED_EXIT %d\n' "$rc"
exit "$rc"
