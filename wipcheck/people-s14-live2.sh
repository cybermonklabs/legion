#!/usr/bin/env bash
# people-s14-live2.sh [CASE]: the live test of S14 alone, with each broker's errors
set -uo pipefail; export GOMAXPROCS=12
go -C packages/envoy test -tags testhooks -count=1 -timeout 15m -v -parallel 11 -run "^TestARevokedRightIsCutWithinTenSeconds\$${1:+/$1}" ./cmd/cipherd >/tmp/o.log 2>&1; rc=$?
grep -aE '^ *--- |^(ok|FAIL|panic)|_test\.go:[0-9]+: ' /tmp/o.log | grep -vE '_test\.go:[0-9]+: > ' | cut -c1-500 | head -150
[ $rc = 0 ] || grep -aiE '"level":"(ERROR|FATAL)"|fatal|refus' /tmp/o.log | cut -c1-900 | sort -u | head -30
echo "S14_LIVE_EXIT $rc"; exit $rc
