#!/usr/bin/env bash
# people-gotest.sh GO-TEST-ARGUMENTS...: go test in packages/envoy with the failures alone, and the whole output packed.
cd packages/envoy || exit 90
go test -tags testhooks "$@" > /tmp/gotest.log 2>&1; a=$?
grep -E '^(ok|FAIL|panic|---|\?)|^ +--- FAIL|_test\.go:[0-9]+:|^#|\.go:[0-9]+:[0-9]+:|WARNING: DATA RACE|test timed out' /tmp/gotest.log | grep -v '"level"' | grep -v '^--- PASS\|no test files' | cut -c1-900 | head -160
echo FULL-BEGIN; gzip -9c /tmp/gotest.log | base64 -w 180; echo FULL-END
echo "gotest $a"; exit $a
