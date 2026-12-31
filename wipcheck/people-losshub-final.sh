#!/usr/bin/env bash
# people-losshub-final.sh [TESTS]: vets, the tests of a loss at the hub three times, their own faults, and the door test under #16496's faults
b=$(dirname "$0"); all=TestALossWaitsForWhatIsAway,TestALossIsCutWithinTenSeconds,TestALossTakenByACopyWithoutAHubIsCut,TestWithoutContactASessionEndsWithItsToken
( cd packages/envoy && for tags in "" testhooks; do go vet -tags "$tags" ./cmd/cipherd ./internal/lossdispatchtest >/tmp/vet.log 2>&1; echo "vet [$tags] $?"; grep -v "^go: down" /tmp/vet.log; done )
bash "$b/people-gotest.sh" -count=3 -parallel 8 -run "^(${all//,/|})\$" ./cmd/cipherd; echo "thrice $?"
bash "$b/why.sh" nats-loss-old-token-let-in nats-loss-rows-by-the-taker; echo "faults $?"
for fault in nats-closer-late-answer-cuts-nothing nats-cut-no-wait-for-a-late-sign-in nats-loss-note-is-only-counted; do
  p=$(find packages/envoy -path '*testdata/mutants*' -name "$fault.patch"); [ -n "$p" ] || { echo "$fault: no patch"; continue; }
  git apply "$p" || { echo "$fault: does not apply"; continue; }
  bash "$b/people-gotest.sh" -count=1 -parallel 8 -run '^(TestALossTakenByACopyWithoutAHubIsCut)$' ./cmd/cipherd; echo "door under $fault $?"
  git apply -R "$p"
done
