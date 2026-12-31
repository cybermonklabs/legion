#!/usr/bin/env bash
# people-lossj2.sh: the small way joined with the cut and #17520: vets in three modes, the notes' tests, the HTTP proof, and the faults of access/store.go
set -uo pipefail; export GOMAXPROCS=12; b=$(dirname "$0"); bad=0
for tags in "" testhooks "testhooks multiprocess"; do go -C packages/envoy vet -tags "$tags" ./... >/tmp/v.log 2>&1; rc=$?; grep -v '^#' /tmp/v.log | grep -v '^go: down' | cut -c1-300 | head -40; echo "LOSSJ2_VET [$tags] $rc"; [ $rc = 0 ] || bad=1; done
bash "$b/people-gotest.sh" -count=1 ./internal/dispatch/access/... ./internal/dispatch/cipher ./internal/lossdispatchtest; rc=$?; echo "LOSSJ2_ACCESS $rc"; [ $rc = 0 ] || bad=1
bash "$b/people-gotest.sh" -count=1 -run 'AccessLoss|Role|Loss|ProjectOwnerCommand' ./cmd/dispatch; rc=$?; echo "LOSSJ2_DISPATCH $rc"; [ $rc = 0 ] || bad=1
bash "$b/people-gotest.sh" -count=1 -run '^TestDispatchRemovalAndHoldStopHTTPWithinTenSeconds$' ./cmd/listener; rc=$?; echo "LOSSJ2_HTTP $rc"; [ $rc = 0 ] || bad=1
bash "$b/why.sh" nats-loss-note-in-the-route nats-loss-noted-though-private-already nats-loss-private-names-people-alone nats-loss-restored-private-writes-none >/tmp/why.log 2>&1; rc=$?; cut -c1-500 /tmp/why.log | tail -n 30; echo "LOSSJ2_FAULTS $rc"; [ $rc = 0 ] || bad=1
echo "LOSSJ2_EXIT $bad"; exit $bad
