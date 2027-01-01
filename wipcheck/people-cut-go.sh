#!/usr/bin/env bash
# people-cut-go.sh: the joined cut: vet of the module in both build modes, and the packages that it changes or that call them
set -uo pipefail; export GOMAXPROCS=12; bad=0; C=./internal/cipher
for tag in none testhooks; do f=(); [ $tag = none ] || f=(-tags $tag); go -C packages/envoy vet "${f[@]}" ./...; rc=$?; echo "CUT_VET_${tag}_EXIT $rc"; [ $rc = 0 ] || bad=1; done
go -C packages/envoy test -tags testhooks -count=3 -run '^TestTheSweep' $C/ends; echo "CUT_SWEEP_EXIT $?"
for p in "$C/closer $C/ends $C/sessionlist $C/sessionpath $C/logindb $C/natscallout $C/config $C/projectaccess ./natsgrant/... ./natslayout/... ./natscred/... ./internal/ciphertoken/... ./internal/testnats/..." "$C/api $C/oauth ./infra/core" ./cmd/cipherd; do
  go -C packages/envoy test -tags testhooks -count=1 -p 3 -timeout 28m $p >/tmp/o.log 2>&1; rc=$?; grep -aE '^(ok|FAIL|panic)|--- FAIL' /tmp/o.log | cut -c1-200; [ $rc = 0 ] || { bad=1; grep -aE '_test\.go:[0-9]+: ' /tmp/o.log | grep -avE '_test\.go:[0-9]+: > ' | cut -c1-500 | tail -60; }; echo "CUT_TEST_EXIT $rc $p"
done
echo "CUT_GO_EXIT $bad"; exit $bad
