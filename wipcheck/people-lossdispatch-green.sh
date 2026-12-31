#!/usr/bin/env bash
# people-lossdispatch-green.sh: the sender's tests against a sender that sends nothing, then every named Go test, then both vets
set -uo pipefail
f=packages/envoy/internal/dispatch/access/lossnotes/lossnotes.go; cp $f /tmp/keep.go
sed -i 's|^func (s \*sender) send(ctx context.Context) (full bool, err error) {|&\n\tif s != nil {\n\t\treturn false, nil\n\t}|' $f
echo "== RED sender"; (cd packages/envoy && go test -tags testhooks -timeout 40s -run 'TestEachLoss|TestAFull|TestWithoutABroker' ./internal/dispatch/access/lossnotes 2>&1 | grep -E '^(ok|FAIL|---)|_test\.go:[0-9]+:' | cut -c1-300 | head -20); cp /tmp/keep.go $f; git diff --stat
r=0
echo "== access, sender, client, store"; bash wipcheck/people-gotest.sh ./internal/dispatch/access/... ./internal/dispatch/cipher || r=1
bash wipcheck/people-gotest.sh -run 'TestEveryTable|TestTheReadRoleReadsNoWithheldColumn|TestTheRolesHold|Migration' ./internal/dispatch/store || r=1
echo "== cmd"; bash wipcheck/people-gotest.sh -run '^(TestProjectOwnerCommandGivesTheProject|TestEachJob.*|Test.*Role.*)$' ./cmd/dispatch || r=1
(cd packages/envoy && go test -v -tags 'testhooks multiprocess' -run '^(TestEveryWorkerJobHasAWorkerAloneRow|TestAWorkerAloneDoesTheWorkOfEachLoop)$' ./cmd/dispatch >/tmp/mp.log 2>&1); m=$?; [ $m = 0 ] || r=1
grep -E '^ *--- (FAIL|PASS).*(access_losses|TestEvery|TestAWorker)|--- FAIL|^(ok|FAIL|#)|_test\.go:[0-9]+:' /tmp/mp.log | cut -c1-400 | head -60; echo "multiprocess $m"
echo "== vet"; P="./internal/dispatch/... ./cmd/dispatch/... ./internal/cipher/wire ./cipherwire"
cd packages/envoy; for t in "" testhooks "testhooks multiprocess"; do go vet -tags "$t" $P > /tmp/vet.log 2>&1; v=$?; grep -v '^#' /tmp/vet.log | head -20; echo "vet [$t] $v"; [ $v = 0 ] || r=1; done
echo "GREEN-EXIT $r"; exit $r
