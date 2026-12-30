#!/bin/bash
# Runs the fan-out harness's tests, then each fault against its own test. Run from the repository's root.
cd packages/envoy || exit 1
go test -race -count=1 -tags natslive -timeout 20m ./internal/fanout/fanouttest/ ./internal/fanout/state/ 2>&1 | grep -v 'INFO envoy nats' | cut -c1-500 | tail -60; bad=${PIPESTATUS[0]}
go test -count=1 -skip '^TestPace$' ./internal/fanout/fanouttest/pace/ ./internal/fanout/fanouttest/cmd/pace/ 2>&1 | tail -20; bad=$((bad + PIPESTATUS[0]))
cd ../..
while read -r patch test; do
  p=packages/envoy/internal/fanout/fanouttest/faults/$patch.patch
  git apply "$p" || { echo "FAULT $patch does not apply"; bad=1; continue; }
  out=$(cd packages/envoy && go test -count=1 -tags natslive -timeout 10m -run "$test" ./internal/fanout/fanouttest/ 2>&1); code=$?
  grep -q -- '--- FAIL' <<<"$out" || { echo "FAULT $patch WAS NOT CAUGHT"; bad=1; }
  echo "FAULT $patch: exit $code"; grep -E '^ *--- FAIL|_test.go:[0-9]+:' <<<"$out" | grep -v 'stores are in memory' | cut -c1-260 | head -4
  git apply -R "$p"
done <<'LIST'
day-before-the-lists-are-taken TestTheDayKeepsItsOrderInALogThatTakesTheListsLate
gap-result-as-copy TestCoveredCopyMakesAStandingGapRow
marked-session-loses-a-copy TestASliceReadsPastASessionThatHoldsItsPlaceAndLosesNoneOfItsCopies
renewal-first-number TestRenewedListRowKeepsOwnFirstWritingAndWriter
renewal-writer-id TestRenewedListRowKeepsOwnFirstWritingAndWriter
server-without-sync TestRigGivesEachMemberTheHubsSync
server-without-wait TestTheProbeTakesOnly|TestRigRefusesServersWhoseLeadersDoNotWait
slice-waits-for-one-session TestASliceReadsPastASessionThatHoldsItsPlaceAndLosesNoneOfItsCopies
LIST
echo "exit $bad"; exit $bad
