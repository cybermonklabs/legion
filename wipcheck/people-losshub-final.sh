#!/usr/bin/env bash
# people-losshub-final.sh [TESTS]: vets, the tests of a loss at the hub three times, their own faults, and each test under the faults of others
b=$(dirname "$0"); all=TestALossWaitsForWhatIsAway,TestALossIsCutWithinTenSeconds,TestALossTakenByACopyWithoutAHubIsCut,TestWithoutContactASessionEndsWithItsToken
( cd packages/envoy && for tags in "" testhooks; do go vet -tags "$tags" ./cmd/cipherd ./internal/lossdispatchtest >/tmp/vet.log 2>&1; echo "vet [$tags] $?"; grep -v "^go: down" /tmp/vet.log; done )
bash "$b/people-gotest.sh" -count=3 -parallel 8 -run "^(${all//,/|})\$" ./cmd/cipherd; echo "thrice $?"
bash "$b/why.sh" nats-loss-old-token-let-in nats-loss-rows-by-the-taker; echo "faults $?"
under() { # FAULT TEST
  local p; p=$(find packages/envoy -path '*testdata/mutants*' -name "$1.patch"); [ -n "$p" ] || { echo "$1: no patch"; return; }
  git apply "$p" || { echo "$1: does not apply"; return; }
  bash "$b/people-gotest.sh" -count=1 -parallel 8 -run "^($2)\$" ./cmd/cipherd; echo "$2 under $1 $?"
  git apply -R "$p"
}
under nats-loss-kept-kind-left TestALossWaitsForWhatIsAway
under nats-loss-note-is-only-counted TestALossIsCutWithinTenSeconds
under nats-closer-late-answer-cuts-nothing TestALossTakenByACopyWithoutAHubIsCut
under nats-cut-no-wait-for-a-late-sign-in TestALossTakenByACopyWithoutAHubIsCut
