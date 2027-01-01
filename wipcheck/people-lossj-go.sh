#!/usr/bin/env bash
# people-lossj-go.sh: vets of the whole module, then the tests of a loss at the hub with their faults
set -uo pipefail; export GOMAXPROCS=12; bad=0
for tags in "" testhooks "testhooks multiprocess"; do go -C packages/envoy vet -tags "$tags" ./... >/tmp/v.log 2>&1; rc=$?; grep -v '^#' /tmp/v.log | grep -v '^go: down' | cut -c1-300 | head -40; echo "LOSSJ_VET [$tags] $rc"; [ $rc = 0 ] || bad=1; done
bash "$(dirname "$0")/people-losshub-final.sh"; echo "LOSSJ_GO_EXIT $bad"
exit $bad
