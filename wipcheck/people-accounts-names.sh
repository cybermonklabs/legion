#!/usr/bin/env bash
# people-accounts-names.sh: the names of all tests and subtests of the packages whose fault patches name them, packed.
cd packages/envoy || exit 1
go test -tags testhooks -count=1 -timeout 20m -v ./natslayout/... ./natsgrant ./internal/cipher/natscallout ./natscensus > /tmp/names.log 2>&1; a=$?
grep -E '^(ok|FAIL|panic|--- FAIL)' /tmp/names.log | cut -c1-200
echo FULL-BEGIN; grep -E '^=== RUN|^ok' /tmp/names.log | gzip -9c | base64 -w 180; echo FULL-END
exit $a
