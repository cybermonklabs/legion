#!/usr/bin/env bash
# people-name-pools.sh: the tests of the program that start copies at a hub, all of them, and three times the one of the pools
cd packages/envoy || exit 1
go test -tags testhooks -count=3 -timeout 10m -v -run 'TestACopyOpensThePoolsOfASignInWholeOnlyForAHub' ./cmd/cipherd > /tmp/pools.log 2>&1; a=$?
files=$(grep -l 'newPathStand' cmd/cipherd/*_test.go); names=$(grep -h '^func Test' $files | sed -E 's/^func (Test[A-Za-z0-9_]*).*/\1/' | grep -v TestACopyOpensThePools | paste -sd'|')
go test -tags testhooks -count=1 -timeout 25m -v -run "^($names)\$" ./cmd/cipherd > /tmp/stands.log 2>&1; b=$?
grep -E '^(ok|FAIL|panic|---| +---)|_test.go' /tmp/pools.log /tmp/stands.log | cut -c1-500 | head -220
echo FULL-BEGIN; cat /tmp/pools.log /tmp/stands.log | gzip -9c | base64 -w 180; echo FULL-END
echo "pools $a, stands $b"; exit $((a + b))
