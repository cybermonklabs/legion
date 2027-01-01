#!/usr/bin/env bash
# people-chain-go.sh FAULT...: the vets of the module in three modes, then each named planted fault
set -uo pipefail; export GOMAXPROCS=12; b=$(dirname "$0"); bad=0
for tags in "" testhooks "testhooks multiprocess"; do go -C packages/envoy vet -tags "$tags" ./... >/tmp/v.log 2>&1; rc=$?; grep -v '^#' /tmp/v.log | grep -v '^go: down' | cut -c1-300 | head -40; echo "CHAIN_VET [$tags] $rc"; [ $rc = 0 ] || bad=1; done
bash "$b/why.sh" "$@" >/tmp/why.log 2>&1; rc=$?; grep -E '^(PASS|FAIL|MISSED|NOT)|mutants' /tmp/why.log | cut -c1-200; grep -vE '^(PASS|WHY|DEADLINE|BASELINE)' /tmp/why.log | tail -8 | cut -c1-300; echo "CHAIN_FAULTS $rc of $#"; [ $rc = 0 ] || bad=1
echo "CHAIN_GO_EXIT $bad"; exit $bad
