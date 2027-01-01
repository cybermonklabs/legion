#!/usr/bin/env bash
# people-s5-o2.sh FAULT...: vet of the proxy, the whole proxy package three times, its tunnel and watch tests once with the race detector, then the faults
set -uo pipefail; export GOMAXPROCS=12
go -C packages/envoy vet -tags testhooks ./internal/cipher/proxy/ ./internal/cipher/requests/ >/tmp/v.log 2>&1; rc=$?; grep -v 'downloading\|^#' /tmp/v.log | cut -c1-300 | head -20; echo "O2_VET_EXIT $rc"; [ $rc = 0 ] || exit 1
show() { grep -aE '^(ok|FAIL|panic)|--- FAIL|DATA RACE|_test\.go:[0-9]+: |[a-z_]+\.go:[0-9]+:[0-9]+: ' "$1" | grep -vE '> (POST|PUT|GET) ' | cut -c1-500 | head -60; }
for i in 1 2 3; do go -C packages/envoy test -tags testhooks -count=1 -timeout 15m ./internal/cipher/proxy/ >/tmp/p.log 2>&1; echo "O2_PROXY_EXIT $i $?"; show /tmp/p.log; done
go -C packages/envoy test -tags testhooks -race -count=1 -v -timeout 20m -run 'Tunnel|Connect|CONNECT|Carried|Carry|Watch|OpenCall|TenSeconds|TenMinutes|Reading|Leaves|Cut|Forward|Grid' ./internal/cipher/proxy/ >/tmp/r.log 2>&1; echo "O2_RACE_EXIT $?"; show /tmp/r.log; echo "O2_RACE_TESTS $(grep -cE '^--- PASS' /tmp/r.log)"
bash wipcheck/why.sh "$@"; echo "FAULTS_EXIT $?"
