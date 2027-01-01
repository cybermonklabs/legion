#!/usr/bin/env bash
# people-s5-rows.sh: each row of the ten-second test and of the grid test with the join's rule taken out, then with it
set -uo pipefail; export GOMAXPROCS=12; F=packages/envoy/internal/cipher/proxy/testdata/mutants/service-end-next-reading-by-the-join.patch
patch -p1 --fuzz=0 <"$F" || exit 1
go -C packages/envoy test -tags testhooks -count=1 -v -timeout 5m -run 'TestOpenCallsAfterALossEndWithinTenSeconds|TestTheWatchBeginsOneReadingInEachIntervalOfItsGrid' ./internal/cipher/proxy/ >/tmp/r.log 2>&1; echo "ROWS_WITHOUT_EXIT $?"
grep -aE '^\s*--- |_test\.go:[0-9]+: ' /tmp/r.log | cut -c1-330
patch -R -p1 --fuzz=0 <"$F" || exit 1
go -C packages/envoy test -tags testhooks -count=1 -v -timeout 5m -run 'TestOpenCallsAfterALossEndWithinTenSeconds|TestTheWatchBeginsOneReadingInEachIntervalOfItsGrid' ./internal/cipher/proxy/ >/tmp/r.log 2>&1; echo "ROWS_WITH_EXIT $?"; grep -aE '^\s*--- ' /tmp/r.log | cut -c1-200
