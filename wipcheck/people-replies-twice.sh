#!/usr/bin/env bash
# people-replies-twice.sh COMMIT: the test of two releases at once with COMMIT's lease.go, and with the tree's; then every lease test of the tree
cd packages/envoy
one() { go test -tags testhooks -count="$2" -v -timeout 100s -run "$3" ./cmd/listener > /tmp/twice.log 2>&1; a=$?
  echo "TWICE $1 exit $a: $(grep -c '^--- PASS' /tmp/twice.log) passed, $(grep -c '^--- FAIL' /tmp/twice.log) failed"; grep -E '^(--- FAIL|panic: |#)|nil pointer|cmd/listener/lease[a-z_]*\.go:[0-9]+|\.go:[0-9]+:[0-9]+:|^ +[a-z_]+_test\.go:[0-9]+: ' /tmp/twice.log | grep -v '"level"' | cut -c1-300 | head -14; }
cp cmd/listener/lease.go /tmp/lease.go; git show "$1:packages/envoy/cmd/listener/lease.go" > cmd/listener/lease.go
one base-lease 1 '^TestTwoReleasesOfOneLeaseAtOnceWriteOneRelease$'
cp /tmp/lease.go cmd/listener/lease.go
one tree 10 '^TestTwoReleasesOfOneLeaseAtOnceWriteOneRelease$'
one lease-tests 1 'Lease|Release|Stop'
echo TWICE-DONE
