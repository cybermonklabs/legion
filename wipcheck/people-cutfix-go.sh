#!/usr/bin/env bash
# people-cutfix-go.sh: the cut's last repairs: vet of the module in both build modes, the changed packages and those that call them
set -uo pipefail; export GOMAXPROCS=12; bad=0; C=./internal/cipher
for tag in none testhooks; do f=(); [ $tag = none ] || f=(-tags $tag); go -C packages/envoy vet "${f[@]}" ./...; rc=$?; echo "CUTFIX_VET_${tag}_EXIT $rc"; [ $rc = 0 ] || bad=1; done
for p in "$C/closer $C/natscallout $C/api $C/ends ./natslevel/... ./internal/holdrecord/... ./cmd/cipher-refgen/... ./infra/cmd/envoy-infra/..." ./cmd/cipherd; do
  go -C packages/envoy test -tags testhooks -count=1 -p 3 -timeout 28m $p >/tmp/o.log 2>&1; rc=$?; grep -aE '^(ok|FAIL|panic)|--- FAIL|no test files|cannot find' /tmp/o.log | cut -c1-200; [ $rc = 0 ] || { bad=1; grep -aE '_test\.go:[0-9]+: |\.go:[0-9]+:[0-9]+: ' /tmp/o.log | cut -c1-500 | tail -60; }; echo "CUTFIX_TEST_EXIT $rc $p"
done
go -C packages/envoy test -race -tags testhooks -count=3 $C/closer; rc=$?; echo "CUTFIX_RACE_EXIT $rc"; [ $rc = 0 ] || bad=1
echo "CUTFIX_GO_EXIT $bad"; exit $bad
