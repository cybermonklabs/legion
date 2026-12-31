#!/usr/bin/env bash
# people-lossdispatch-half.sh: the joined tests' half of Dispatch, twenty times, then the access tests and the vets of each package that reaches the change
set -uo pipefail; r=0
bash wipcheck/people-gotest.sh -count=20 ./internal/lossdispatchtest || r=1
bash wipcheck/people-gotest.sh ./internal/dispatch/access/... ./internal/dispatch/cipher || r=1
echo "== the wiring without its broker"; f=packages/envoy/cmd/dispatch/startup_late_background.go; cp $f /tmp/keep.go
sed -i 's|if boot.AgentSecretsURL != "" {|if boot.AgentSecretsURL == "none" {|' $f; git diff --stat -- $f
(cd packages/envoy && go test -v -timeout 90s -tags "testhooks multiprocess" -run '^TestAWorkerAloneDoesTheWorkOfEachLoop$' ./cmd/dispatch >/tmp/mp.log 2>&1); m=$?; grep -E -A1 '^ *--- FAIL|read worker fixture or result' /tmp/mp.log | cut -c1-300 | head -20; echo "wiring $m"; [ $m = 1 ] || r=1; cp /tmp/keep.go $f
cd packages/envoy; for t in "" testhooks "testhooks multiprocess"; do go vet -tags "$t" ./internal/lossdispatchtest ./internal/dispatch/... ./cmd/dispatch/... > /tmp/vet.log 2>&1; v=$?; grep -v '^#' /tmp/vet.log | head -20; echo "vet [$t] $v"; [ $v = 0 ] || r=1; done
echo "HALF-EXIT $r"; exit $r
