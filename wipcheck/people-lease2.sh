#!/usr/bin/env bash
# people-lease2.sh: the lease tests of the listener with the repair.
cd packages/envoy || exit 90
go vet -tags testhooks ./cmd/listener/ > /tmp/vet.log 2>&1; echo "VET_EXIT $?"; head -c 1500 /tmp/vet.log
go test -race -count=10 -tags testhooks -run '^TestTwoReleasesOfOneLeaseAtOnceWriteOneRelease$' -v ./cmd/listener/ > /tmp/two.log 2>&1; echo "TWO_EXIT $?"; echo "TWO_PASSES $(grep -c '^--- PASS' /tmp/two.log)"; grep -E '^(ok|FAIL|panic|---.*FAIL)' /tmp/two.log | head -5
go test -tags testhooks -run 'Lease|HandBack|Release|TakeOver|Lane' -v ./cmd/listener/ > /tmp/all.log 2>&1; echo "LEASE_EXIT $?"; echo "LEASE_TESTS $(grep -c '^--- PASS' /tmp/all.log) passed $(grep -c '^--- SKIP' /tmp/all.log) skipped $(grep -c '^--- FAIL' /tmp/all.log) failed"; grep -E '^(ok|FAIL|panic|--- FAIL|--- SKIP)' /tmp/all.log | cut -c1-200 | head -20
