#!/usr/bin/env bash
# people-losshttp1.sh: step 7, part 1: both vets, the test three times, then under each fault.
here=$(cd "$(dirname "$0")" && pwd)
T=TestDispatchRemovalAndHoldStopHTTPWithinTenSeconds
(cd packages/envoy && for tags in "" testhooks; do go vet -tags "$tags" ./cmd/listener ./internal/lossdispatchtest ./cmd/cipherd; echo "vet [$tags] $?"; done)
bash "$here/people-gotest.sh" -count=3 -run "^$T\$" ./cmd/listener; echo "three times $?"
grep -hE 'took its last request|last requests passed|^ *--- ' /tmp/gotest.log
for f in nats-loss-eight-seconds-on-both-sides nats-loss-note-is-only-counted; do
  p=$(find packages/envoy -path '*testdata/mutants*' -name "$f.patch"); git apply "$p" || { echo "$f does not apply"; continue; }
  bash "$here/people-gotest.sh" -count=1 -run "^$T\$" ./cmd/listener | grep -v '^[A-Za-z0-9+/=]*$'; echo "under $f ${PIPESTATUS[0]}"
  grep -hE 'took its last request|took a request|last requests passed|^ *--- ' /tmp/gotest.log
  git apply -R "$p"
done
