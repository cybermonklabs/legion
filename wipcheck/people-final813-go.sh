#!/usr/bin/env bash
# people-final813-go.sh: vet of the module in both build modes, the changed packages and those that call them
set -uo pipefail; export GOMAXPROCS=12; bad=0
for tag in none testhooks; do f=(); [ $tag = none ] || f=(-tags $tag); go -C packages/envoy vet "${f[@]}" ./...; rc=$?; echo "FINAL813_VET_${tag}_EXIT $rc"; [ $rc = 0 ] || bad=1; done
for p in "./internal/oidc/... ./internal/cipher/... ./internal/login/... ./internal/holdrecord/... ./internal/testnats/... ./natslevel/... ./cmd/cipher-refgen/..." ./cmd/cipherd; do
  go -C packages/envoy test -tags testhooks -count=1 -p 4 -timeout 28m $p >/tmp/o.log 2>&1; rc=$?; grep -aE '^(ok|FAIL|panic)|--- FAIL|cannot find' /tmp/o.log | cut -c1-200; [ $rc = 0 ] || { bad=1; grep -aE '_test\.go:[0-9]+: |\.go:[0-9]+:[0-9]+: ' /tmp/o.log | cut -c1-500 | tail -60; }; echo "FINAL813_TEST_EXIT $rc $p"
done
echo "FINAL813_GO_EXIT $bad"; exit $bad
