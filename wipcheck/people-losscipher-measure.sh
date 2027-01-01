#!/usr/bin/env bash
# people-losscipher-measure.sh: the time of EndLost beside 20,000 and 60,000 live tokens
set -uo pipefail
O=packages/envoy/internal/cipher/oauth
cp wipcheck/people-losscipher-measuretest.sh $O/zz_measure_test.go
go -C packages/envoy test -v -tags testhooks -count=1 -timeout 28m -run '^TestMeasureEndLost$' ./internal/cipher/oauth >/tmp/m.log 2>&1; rc=$?
grep -aE 'MEASURE|_test\.go:[0-9]+|^ok|^FAIL|^panic' /tmp/m.log | cut -c1-600; echo "MEASURE_EXIT $rc"; rm $O/zz_measure_test.go; exit $rc
