#!/usr/bin/env bash
# people-follow-go.sh: #16813 on the joined cut: vet in both build modes, and the packages that it changes or that call them
set -uo pipefail; export GOMAXPROCS=12; bad=0; C=./internal/cipher
for tag in none testhooks; do f=(); [ $tag = none ] || f=(-tags $tag); go -C packages/envoy vet "${f[@]}" ./...; rc=$?; echo "FOLLOW_VET_${tag}_EXIT $rc"; [ $rc = 0 ] || bad=1; done
for p in "./internal/login/... ./accesswire/... ./internal/fold/... ./internal/oidc/... $C/natscallout" "$C/closer $C/ends $C/sessionlist $C/sessionpath $C/logindb $C/config $C/projectaccess $C/edge ./natsgrant/... ./natslayout/... ./natscred/... ./internal/testnats/..." "$C/api $C/oauth ./infra/core" ./cmd/cipherd; do
  go -C packages/envoy test -tags testhooks -count=1 -p 3 -timeout 40m $p >/tmp/o.log 2>&1; rc=$?; grep -aE '^(ok|FAIL|panic)|--- FAIL' /tmp/o.log | cut -c1-200; [ $rc = 0 ] || { bad=1; grep -aE '_test\.go:[0-9]+: ' /tmp/o.log | grep -avE '_test\.go:[0-9]+: > ' | cut -c1-500 | tail -60; }; echo "FOLLOW_TEST_EXIT $rc $p"
done
echo "FOLLOW_GO_EXIT $bad"; exit $bad
