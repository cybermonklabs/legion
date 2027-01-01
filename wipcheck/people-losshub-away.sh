#!/usr/bin/env bash
# people-losshub-away.sh: vets, the test of what is away three times, and then with each fault that gives a limited member a token
b=$(dirname "$0"); one='^(TestALossWaitsForWhatIsAway)$'
( cd packages/envoy && for tags in "" testhooks; do go vet -tags "$tags" ./cmd/cipherd >/tmp/vet.log 2>&1; echo "vet [$tags] $?"; grep -v "^go: down" /tmp/vet.log; done )
bash "$b/people-gotest.sh" -count=3 -run "$one" ./cmd/cipherd; echo "thrice $?"
for fault in nats-loss-own-sign-in-unasked nats-loss-kept-kind-left; do
  p=$(find packages/envoy -path '*testdata/mutants*' -name "$fault.patch"); git apply "$p" || exit 90
  bash "$b/people-gotest.sh" -count=1 -run "$one" ./cmd/cipherd; echo "away under $fault $?"; git apply -R "$p"
done
