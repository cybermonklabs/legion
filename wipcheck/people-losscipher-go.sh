#!/usr/bin/env bash
# people-losscipher-go.sh PACKAGES...: vet in both build modes of what imports the changed packages, then the packages' tests, failures alone
set -uo pipefail; export GOMAXPROCS=12; bad=0
for tag in none testhooks; do f=(); [ $tag = none ] || f=(-tags $tag); go -C packages/envoy vet "${f[@]}" ./... >/tmp/v.log 2>&1; rc=$?; grep -v '^#' /tmp/v.log | cut -c1-300 | head -40; echo "LOSS_VET_${tag}_EXIT $rc"; [ $rc = 0 ] || bad=1; done
for p in "$@"; do
  go -C packages/envoy test -tags testhooks -count=1 -timeout 28m $p >/tmp/o.log 2>&1; rc=$?; grep -aE '^(ok|FAIL|panic)|--- FAIL|cannot find' /tmp/o.log | cut -c1-200; [ $rc = 0 ] || { bad=1; grep -aE '_test\.go:[0-9]+: |\.go:[0-9]+:[0-9]+: ' /tmp/o.log | cut -c1-600 | tail -80; }; echo "LOSS_TEST_EXIT $rc $p"
done
echo "LOSS_GO_EXIT $bad"; exit $bad
