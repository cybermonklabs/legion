#!/usr/bin/env bash
# people-lease.sh: the lease tests of the listener with the repair, then the test of two releases on main's lease.go, which must fail.
cd packages/envoy || exit 90
go vet -tags testhooks ./cmd/listener/ > /tmp/vet.log 2>&1; echo "VET_EXIT $?"; head -c 1500 /tmp/vet.log
go test -race -count=10 -tags testhooks -run '^TestTwoReleasesOfOneLeaseAtOnceWriteOneRelease$' -v ./cmd/listener/ > /tmp/two.log 2>&1; echo "TWO_EXIT $?"; echo "TWO_PASSES $(grep -c '^--- PASS' /tmp/two.log)"; grep -E '^(ok|FAIL|panic|---.*FAIL)' /tmp/two.log | head -5
go test -tags testhooks -run 'Lease|HandBack|Release|TakeOver|Lane' -v ./cmd/listener/ > /tmp/all.log 2>&1; echo "LEASE_EXIT $?"; echo "LEASE_TESTS $(grep -c '^--- PASS' /tmp/all.log) passed $(grep -c '^--- SKIP' /tmp/all.log) skipped $(grep -c '^--- FAIL' /tmp/all.log) failed"; grep -E '^(ok|FAIL|panic|--- FAIL|--- SKIP)' /tmp/all.log | cut -c1-200 | head -20
cp cmd/listener/lease.go /tmp/keep.go; cp ../../wipcheck/lease-main.go.txt cmd/listener/lease.go
go test -count=3 -tags testhooks -run '^TestTwoReleasesOfOneLeaseAtOnceWriteOneRelease$' -v ./cmd/listener/ > /tmp/old.log 2>&1; echo "OLD_EXIT $?"; grep -E '^(ok|FAIL|panic|--- |.*lease\.go:[0-9]+)' /tmp/old.log | cut -c1-200 | head -8
cp /tmp/keep.go cmd/listener/lease.go
