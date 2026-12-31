#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy test -tags testhooks -count=1 -v -run '^TestTheFollowerAsksAgainAfterAnAnswerThatAnotherCopyOvertook$' ./internal/login/people
rc=$?
printf 'F4B_OVERTAKEN_RED_EXIT %d\n' "$rc"
exit "$rc"
