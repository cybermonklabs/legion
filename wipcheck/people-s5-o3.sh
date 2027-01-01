#!/usr/bin/env bash
# people-s5-o3.sh: vet in three modes and the packages that the join touches, then the proxy's tunnel and watch tests once with the race detector
set -uo pipefail; bash wipcheck/people-losscipher-fixgo.sh ./internal/cipher/proxy/ ./internal/cipher/requests/ ./internal/cipher/projectaccess/ ./internal/cipher/oauth/ 2>&1 | grep -v 'go: downloading'
export GOMAXPROCS=12
go -C packages/envoy test -tags testhooks -race -count=1 -v -timeout 8m -run 'Tunnel|Connect|CONNECT|Carried|Carry|Watch|OpenCall|TenSeconds|TenMinutes|Reading|Leaves|Cut|Forward|Grid' ./internal/cipher/proxy/ >/tmp/r.log 2>&1; echo "O3_RACE_EXIT $? passed $(grep -c '^--- PASS' /tmp/r.log) races $(grep -c 'DATA RACE' /tmp/r.log)"
grep -aE '^\s*--- FAIL|gave up waiting' /tmp/r.log | head -12 | cut -c1-2600
