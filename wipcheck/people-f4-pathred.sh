#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy test -tags testhooks -count=1 -v -run '^(TestFirstPathsCannotOutrunTheListThatJudgedThem|TestAListenerRenewsAStoredPathDespiteLostAuthority|TestTheRightOfATokenNamesWhomTheListKnows|TestAKindThatNobodyCanTellRefusesWithItsCause)$' ./internal/cipher/sessionpath
rc=$?
printf 'F4_PATH_RED_EXIT %d\n' "$rc"
exit "$rc"
