#!/usr/bin/env bash
# people-s14-vet.sh: go vet of the whole module in its three build modes
set -uo pipefail; export GOMAXPROCS=12; bad=0
for tags in '' testhooks 'testhooks multiprocess'; do go -C packages/envoy vet -tags "$tags" ./... >/tmp/v.log 2>&1; rc=$?; grep -v '^#' /tmp/v.log | cut -c1-300 | head -40; echo "S14_VET_EXIT $rc '$tags'"; [ $rc = 0 ] || bad=1; done
echo "S14_VETS_EXIT $bad"; exit $bad
