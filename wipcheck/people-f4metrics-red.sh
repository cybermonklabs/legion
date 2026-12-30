#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy vet -tags testhooks ./internal/login/people
rc=$?; printf 'F4METRICS_RED_VET_EXIT %d\n' "$rc"; [ "$rc" = 0 ] || exit "$rc"
go -C packages/envoy test -tags testhooks -count=1 -timeout 120s -run '^TestDispatchFailureMetricsAndContactAlarm$' ./internal/login/people
rc=$?; printf 'F4METRICS_RED_EXIT %d\n' "$rc"
exit "$rc"
