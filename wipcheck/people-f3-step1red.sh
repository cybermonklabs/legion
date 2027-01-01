#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy test -tags testhooks -count=1 -v -run '^TestLossResolutionUsesAdmittedAuthority$' ./internal/login/people
rc=$?
printf 'F3_STEP1_RED_EXIT %d\n' "$rc"
exit "$rc"
