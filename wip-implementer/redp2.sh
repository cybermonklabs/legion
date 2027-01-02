#!/bin/bash
# the tests of the second push on the build where each rule is taken out; then the inventory with no staged order
cd "$(dirname "$0")"; R=$(cat heads.red) I=$(cat heads.redinv) A=//packages/envoy/internal/dispatch/api/tests E=//packages/envoy/internal/dispatch
LINES_MAX=60 ./rt.sh $R rt-red-p2-delivery.log '^(TestALateOrderIsNotPublished.*|TestAnOrderWhoseNoticeWasLost.*|TestAReadOfAnOrderThatNeverReturns.*|TestAnOrderReadBeforeAReread.*|TestAProjectWhoseRereadIsBeingTaken.*|TestAWriteStagesOnlyAProject.*|TestAStateWriteStagesOnly.*)$' $A/delivery:delivery_test_shard_1 > rt-red-p2-delivery.sum 2>&1 &
sleep 90
./rt.sh $R rt-red-p2-turns.log '^(TestAWriteThatFeedsTwoControllersTakesTheirProjectsInTheOrderOfTheKeys|TestTheOrderOfAProjectWaitsForTheProjectsRowWithoutTheProject)$' $A/issues:issues_test_shard_1 $A/rest:rest_test_shard_1 > rt-red-p2-turns.sum 2>&1 &
sleep 30
./rt.sh $I rt-red-p2-inventory.log '^TestNoWriteMovesTheOrderAtTheSameRevision' $E/deliveryrank/integration:integration_test > rt-red-p2-inventory.sum 2>&1 &
wait; for f in delivery turns inventory; do echo "== $f"; grep -E '^exit|--- FAIL|--- PASS|_test.go:' rt-red-p2-$f.sum | cut -c1-260; done
