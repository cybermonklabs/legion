#!/usr/bin/env bash
# people-poollist.sh: each connection to the login's database with its last statement, at the start of the second copy, after a look and in the middle of one
set -uo pipefail; export GOMAXPROCS=12; cd packages/envoy
PROBE_CODE=whole go test -tags testhooks -count=2 -v -run '^TestProbeOfThePoolCount$' ./cmd/cipherd >/tmp/p1.log 2>&1; echo "POOLLIST_EXIT $?"; grep -aE 'PROBE|LIST|^--- |^FAIL|\.go:[0-9]+:' /tmp/p1.log | sed -E 's/^ *zz_pool_probe_test.go:[0-9]+: //' | cut -c1-230
