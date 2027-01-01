#!/usr/bin/env bash
# people-losshub-rows.sh: each test of a loss at the hub once, alone
b=$(dirname "$0")
for one in TestALossWaitsForWhatIsAway TestALossIsCutWithinTenSeconds TestALossTakenByACopyWithoutAHubIsCut; do
  bash "$b/people-gotest.sh" -count=1 -parallel 8 -run "^($one)\$" ./cmd/cipherd; echo "$one $?"
done
