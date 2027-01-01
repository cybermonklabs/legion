#!/usr/bin/env bash
# people-lossdispatch-whole.sh: every named Go test, the job's wiring taken away, each planted fault with its assertion, then the vets
set -uo pipefail; r=0
echo "== access, sender, client, half, store"; bash wipcheck/people-gotest.sh ./internal/dispatch/access/... ./internal/dispatch/cipher ./internal/dispatch/api/apitest/lossdispatch || r=1
bash wipcheck/people-gotest.sh -run 'TestEveryTable|TestTheReadRoleReadsNoWithheldColumn|TestTheRolesHold|Migration' ./internal/dispatch/store || r=1
echo "== cmd"; bash wipcheck/people-gotest.sh -run '^(TestProjectOwnerCommandGivesTheProject|TestEachJob.*|Test.*Role.*|Test.*Series.*)$' ./cmd/dispatch || r=1
mp() { (cd packages/envoy && go test -v -timeout "${2:-600s}" -tags "testhooks multiprocess" -run "$1" ./cmd/dispatch >/tmp/mp.log 2>&1); m=$?; grep -E '^ *--- (FAIL|PASS).*(access_losses|TestEvery|TestAWorker)|--- FAIL|^(ok|FAIL|#)|_test\.go:[0-9]+:' /tmp/mp.log | cut -c1-400 | head -40; echo "multiprocess $m"; return $m; }
mp '^(TestEveryWorkerJobHasAWorkerAloneRow|TestAWorkerAloneDoesTheWorkOfEachLoop)$' || r=1
echo "== the wiring without its broker"; f=packages/envoy/cmd/dispatch/startup_late_background.go; cp $f /tmp/keep.go
sed -i 's|if boot.AgentSecretsURL != "" {|if boot.AgentSecretsURL == "none" {|' $f; git diff --stat -- $f; mp "^TestAWorkerAloneDoesTheWorkOfEachLoop\$" 90s && { echo "NOT CAUGHT"; r=1; }; cp /tmp/keep.go $f
echo "== faults"; bash wipcheck/why.sh $(cd packages/envoy/internal/dispatch/access/testdata/mutants && ls nats-loss-*.patch | sed 's/\.patch$//') > /tmp/why.log 2>&1; w=$?; cut -c1-700 /tmp/why.log | tail -n 80; echo "faults $w"; [ $w = 0 ] || r=1
echo "== vet"; P="./internal/dispatch/... ./cmd/dispatch/... ./internal/cipher/wire ./cipherwire"
cd packages/envoy; for t in "" testhooks "testhooks multiprocess"; do go vet -tags "$t" $P > /tmp/vet.log 2>&1; v=$?; grep -v '^#' /tmp/vet.log | head -20; echo "vet [$t] $v"; [ $v = 0 ] || r=1; done
echo "WHOLE-EXIT $r"; exit $r
