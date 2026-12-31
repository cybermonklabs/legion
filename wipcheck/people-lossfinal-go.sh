#!/usr/bin/env bash
# people-lossfinal-go.sh: the vets of the module in three modes, the probe's own tests, and each planted fault of the small way
set -uo pipefail; export GOMAXPROCS=12; b=$(dirname "$0"); bad=0
for tags in "" testhooks "testhooks multiprocess"; do go -C packages/envoy vet -tags "$tags" ./... >/tmp/v.log 2>&1; rc=$?; grep -v '^#' /tmp/v.log | grep -v '^go: down' | cut -c1-300 | head -40; echo "LOSSFINAL_VET [$tags] $rc"; [ $rc = 0 ] || bad=1; done
bash packages/envoy/scripts/revocation-check.test.sh 2>&1 | tail -5; rc=${PIPESTATUS[0]}; echo "LOSSFINAL_PROBE $rc"; [ $rc = 0 ] || bad=1
mapfile -t F < <(find packages/envoy -path '*testdata/mutants/nats-loss-*.patch' -printf '%f\n' | sed 's/\.patch$//' | sort); echo "LOSSFINAL_FAULTS_FOUND ${#F[@]}"
bash "$b/why.sh" "${F[@]}" >/tmp/why.log 2>&1; rc=$?; grep -E '^(PASS|FAIL|MISSED|NOT)|mutants' /tmp/why.log | cut -c1-160; grep -vE '^(PASS|WHY|DEADLINE|BASELINE)' /tmp/why.log | tail -5 | cut -c1-300; echo "LOSSFINAL_FAULTS $rc"; [ $rc = 0 ] || bad=1
echo "LOSSFINAL_GO_EXIT $bad"; exit $bad
