#!/usr/bin/env bash
# people-keptb-repeat.sh: the new tests of both commits ten times, and three times with the race detector
rc=0
for x in "10" "3 -race"; do
  bash wipcheck/people-sweep-repeat.sh $x || rc=1
  (cd packages/envoy && go test -tags testhooks -count=${x%% *} ${x#"${x%% *}"} -timeout 30m -run '^TestTheChangedSessions' ./internal/cipher/sessionpath/) || rc=1
  echo "KEPTB_REPEAT [$x] so far $rc"
done
echo "KEPTB_REPEATS_EXIT $rc"; exit $rc
