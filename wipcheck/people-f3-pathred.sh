#!/usr/bin/env bash
set -uo pipefail
export GOMAXPROCS=8
go -C packages/envoy test -tags testhooks -count=1 -v -run '^TestOnlyAPositivelyStoredLegacyPathIsExcludedFromAProjectCut$' ./internal/cipher/sessionpath
rc=$?
printf 'F3_PATH_RED_EXIT %d\n' "$rc"
exit "$rc"
