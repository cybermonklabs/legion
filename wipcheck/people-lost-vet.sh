#!/usr/bin/env bash
# people-lost-vet.sh: both vets of the whole module
cd packages/envoy || exit 2
timeout 120 go mod download 2>&1 | tail -1
bad=0
for t in "" testhooks; do go vet ${t:+-tags "$t"} ./... 2>&1; rc=$?; echo "=== vet of the whole module, tags=${t:-none} rc=$rc"; [ $rc = 0 ] || bad=1; done
exit $bad
