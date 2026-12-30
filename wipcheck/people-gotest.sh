#!/usr/bin/env bash
# people-gotest.sh GO-TEST-ARGUMENTS...: go test in packages/envoy with the failures and the tests of ten seconds and more alone, and the whole output packed.
cd packages/envoy || exit 90
go test -v -tags testhooks "$@" > /tmp/gotest.log 2>&1; a=$?
grep -E '^(ok|FAIL|panic|--- FAIL|\?)|^ +--- FAIL|^ *--- (PASS|SKIP).*\([1-9][0-9]+\.[0-9]+s\)|_test\.go:[0-9]+:|^#|\.go:[0-9]+:[0-9]+:|WARNING: DATA RACE|test timed out' /tmp/gotest.log > /tmp/shown.log
awk '/^ *--- FAIL/{print; f=1; next} /^ *--- |^=== |^(ok|FAIL|panic|\?|#)/{f=0} f||!/_test\.go:/' /tmp/shown.log | grep -v '"level"\|no test files' | cut -c1-900 | head -160
echo "TESTS $(grep -cE '^ *--- PASS' /tmp/gotest.log) passed, $(grep -cE '^ *--- SKIP' /tmp/gotest.log) skipped, $(grep -cE '^ *--- FAIL' /tmp/gotest.log) failed"
echo FULL-BEGIN; gzip -9c /tmp/gotest.log | base64 -w 180; echo FULL-END
echo "gotest $a"; exit $a
