#!/usr/bin/env bash
# people-pools.sh: what each pattern counts after a look and in the middle of one; the repaired test 15 times; then both on a pool that opens its connections only when asked
set -uo pipefail; export GOMAXPROCS=12; cd packages/envoy
T='^TestACopyOpensThePoolsOfASignInWholeOnlyForAHub$/^a-hub-before-its-first-sign-in$'
go vet -tags testhooks ./cmd/cipherd || { echo "POOLS: does not compile"; exit 1; }
PROBE_CODE=whole go test -tags testhooks -count=3 -v -run '^TestProbeOfThePoolCount$' ./cmd/cipherd >/tmp/p1.log 2>&1; echo "POOLS_PROBE_EXIT $?"; grep -aE 'PROBE|^--- |^FAIL|\.go:[0-9]+:' /tmp/p1.log | cut -c1-200 | sort | uniq -c
go test -tags testhooks -count=15 -v -run "$T" ./cmd/cipherd >/tmp/p2.log 2>&1; echo "POOLS_TEST_EXIT $?"; grep -aE '^ *--- (PASS|FAIL)|open connections' /tmp/p2.log | sed -E 's/\([0-9.]+s\)//' | cut -c1-200 | sort | uniq -c
go test -tags testhooks -count=1 -v -run '^TestACopyOpensThePoolsOfASignInWholeOnlyForAHub$' ./cmd/cipherd >/tmp/p2b.log 2>&1; echo "POOLS_WHOLE_TEST_EXIT $?"
f=internal/cipher/logindb/logindb.go
sed -i 's/config.MaxConns, config.MinConns, config.MinIdleConns = int32(size), int32(size), 0/config.MaxConns, config.MinConns, config.MinIdleConns = int32(size), 0, 0/' $f
sed -i 's/^	pools := slices.Clone(d.pools)$/	pools := slices.Clone(d.pools)[:0]/' $f; git diff --stat -- $f | tail -1; git diff -- $f | grep -cE '^\+[^+]'
PROBE_CODE=opens-when-asked go test -tags testhooks -count=3 -v -run '^TestProbeOfThePoolCount$' ./cmd/cipherd >/tmp/p3.log 2>&1; echo "POOLS_PROBE_CONTROL_EXIT $?"; grep -aE 'PROBE|^--- |^FAIL|\.go:[0-9]+:' /tmp/p3.log | cut -c1-200 | sort | uniq -c
go test -tags testhooks -count=3 -v -run "$T" ./cmd/cipherd >/tmp/p4.log 2>&1; echo "POOLS_CONTROL_EXIT $? (1 is right)"; grep -aE '^ *--- (PASS|FAIL)|_test\.go:[0-9]+:' /tmp/p4.log | sed -E 's/\([0-9.]+s\)//' | cut -c1-240 | sort | uniq -c
