#!/usr/bin/env bash
# people-lossdispatch-half.sh: the joined tests' half of Dispatch, twenty times, then the access tests and the vets of each package that reaches the change
set -uo pipefail; r=0
bash wipcheck/people-gotest.sh -count=20 ./internal/lossdispatchtest || r=1
bash wipcheck/people-gotest.sh ./internal/dispatch/access/... ./internal/dispatch/cipher || r=1
cd packages/envoy; for t in "" testhooks "testhooks multiprocess"; do go vet -tags "$t" ./internal/lossdispatchtest ./internal/dispatch/... ./cmd/dispatch/... > /tmp/vet.log 2>&1; v=$?; grep -v '^#' /tmp/vet.log | head -20; echo "vet [$t] $v"; [ $v = 0 ] || r=1; done
echo "HALF-EXIT $r"; exit $r
