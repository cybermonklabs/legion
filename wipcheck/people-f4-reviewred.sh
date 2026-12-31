#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy test -tags testhooks -count=1 -v -run '^TestAnIntrospectionThatAsksIsAnsweredTheStoredPathAndTheHubsJudgement$' ./internal/cipher/oauth
rc=$?
printf 'F4_REVIEW_RED_EXIT %d\n' "$rc"
exit "$rc"
