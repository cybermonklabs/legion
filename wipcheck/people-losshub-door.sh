#!/usr/bin/env bash
# people-losshub-door.sh: both tests of a loss at the hub, each alone and then together three times, the vets, and the faults of the hub
b=$(dirname "$0")
for one in TestALossTakenByACopyWithoutAHubIsCut TestALossIsCutWithinTenSeconds; do
  bash "$b/people-gotest.sh" -count=1 -parallel 8 -run "^($one)\$" ./cmd/cipherd; echo "$one $?"
done
bash "$b/people-gotest.sh" -count=3 -parallel 8 -run '^(TestALossTakenByACopyWithoutAHubIsCut|TestALossIsCutWithinTenSeconds)$' ./cmd/cipherd; echo "thrice $?"
( cd packages/envoy && for tags in "" testhooks; do go vet -tags "$tags" ./cmd/cipherd ./internal/lossdispatchtest >/tmp/vet.log 2>&1; echo "vet [$tags] $?"; grep -v "^go: down" /tmp/vet.log; done )
bash "$b/why.sh" nats-loss-old-token-let-in nats-loss-rows-by-the-taker nats-closer-late-answer-cuts-nothing nats-cut-no-wait-for-a-late-sign-in; echo "faults $?"
