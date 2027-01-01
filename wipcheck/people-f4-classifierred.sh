#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy test -tags testhooks -count=1 -v -run '^(TestMemberClassificationUsesDispatchAndExactWorkspaceDomains|TestTheLoginClassifiesTheHoldGatesYoungAndKeptAnswers)$' ./internal/cipher/projectaccess
rc=$?
printf 'F4_CLASSIFIER_RED_EXIT %d\n' "$rc"
exit "$rc"
