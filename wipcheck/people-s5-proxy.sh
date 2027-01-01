#!/usr/bin/env bash
# people-s5-proxy.sh [RUN]: vet of the proxy and its tests, each failed one with its first lines
set -uo pipefail; export GOMAXPROCS=12; run=${1:-.}
go -C packages/envoy vet -tags testhooks ./internal/cipher/proxy/ >/tmp/s5v.log 2>&1; rc=$?; cut -c1-300 /tmp/s5v.log | head -60; echo "S5_VET_EXIT $rc"
[ $rc = 0 ] || { go -C packages/envoy test -tags testhooks -gcflags=-e -run '^$' ./internal/cipher/proxy/ 2>&1 | cut -c1-300 | head -60; exit 1; }
go -C packages/envoy test -tags testhooks -count=1 -timeout 20m -run "$run" ./internal/cipher/proxy/ >/tmp/s5.log 2>&1; rc=$?
grep -E '^\s*--- (FAIL|SKIP)|^(ok|FAIL|panic|goroutine .*running)|_test.go:[0-9]+:|DATA RACE|deadlock' /tmp/s5.log | cut -c1-520 | head -${LINES_MAX:-220}
echo "S5_TEST_EXIT $rc"
