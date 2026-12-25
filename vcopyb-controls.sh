#!/usr/bin/env bash
# vcopyb-controls.sh <nn>...: for each named copy rules case CRnn, applies each of its controls in
# turn to this checkout, shows the patch's diffstat, runs the control's lowest tests, then the
# case's record run (TestMarksVCopy15CRnn, record settings), then reverses the patch.
# Scratch only (VCopyB, INFRA-9512); never in the pull request.
set -uo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"
controls=packages/envoy/internal/fanout/controls

# case|control|lowest tests (package:Test ...)|record run bound; case "-" runs no record run.
table='
01|cr01-record-first|store:TestACrashAfterEachMarkWriteStepReplaysToOneRecord scan:TestACrashBetweenCopyAndRecordReplaysTheMark|15m
02|cr02-copy-no-cas|store:TestWriteOwnKeyIsFencedByTheOwnerKey|15m
02|cr02-copy-outside-batch|store:TestWriteOwnKeyIsFencedByTheOwnerKey|15m
02|cr02-record-no-cas|store:TestARecordWriteNeverLowersTheVersion|15m
03|cr03-tie-unsettled|marks:TestTheReconcileDecisionTable|15m
04|cr04-end-at-record-version|scan:TestARefusedRetakeKeepsAPendingEnd|15m
05|copy-forward-at-restart|scan:TestACopyNewerThanItsRecordIsWrittenBackAtAPlainStart|15m
06|cr06-tombstone-n-only|marks:TestApplyMarkTable|35m
06|cr06-purge-no-cas|scan:TestATombstoneGoesAfter96Hours|35m
07|cr07-kind-lost|scan:TestARepairLosesNoAppliedMark|15m
08|cr08-create-no-expectation|store:TestWriteOwnKeyIsFencedByTheOwnerKey|15m
09|cr09-purge-pending-tombstone|scan:TestATombstoneGoesAfter96Hours scan:TestAPendingViewSurvivesARestart|15m
10|cr10-forward-any-store|marks:TestTheReconcileDecisionTable scan:TestADeletedRecordDoesNotComeBackAfterARepair|35m
11|cr11-delete-under-fanout|marks:TestTheReconcileDecisionTable scan:TestARepairLosesNoAppliedMark|15m
11|cr11-tombstone-deletes-record|marks:TestTheReconcileDecisionTable scan:TestARepairLosesNoAppliedMark|15m
12|cr12-raise-forward|marks:TestTheReconcileDecisionTable scan:TestAnEnvoyFanoutRestoreWritesARefusedCreateBack|15m
13|cr13-no-reconcile-on-recovery|scan:TestADeletedRecordDoesNotComeBackAfterARepair|35m
14|cr14-tombstone-both-changed|marks:TestTheReconcileDecisionTable scan:TestARepairLosesNoAppliedMark|15m
15|cr15-writeback-after-repair|marks:TestTheReconcileDecisionTable scan:TestACrashBetweenCopyAndRecordReplaysTheMark|15m
16|cr16-drop-refused-forward|scan:TestAFullBucketHoldsOnlyThePartitionsMarkWork|30m
16|cr16-writeback-refused-forward|scan:TestAFullBucketHoldsOnlyThePartitionsMarkWork|30m
16|cr16-retry-per-rewake|scan:TestAFullBucketHoldsOnlyThePartitionsMarkWork|30m
-|cr16-forward-before-delete|scan:TestAFullBucketHoldsOnlyThePartitionsMarkWork|-
17|cr17-empty-no-forward|scan:TestARepairLosesNoAppliedMark|15m
17|cr17-empty-no-wake|scan:TestARepairLosesNoAppliedMark|15m
18|cr18-missing-deletes|scan:TestAMissingIdentityRecordCountsAsAChange|15m
19|cr19-copy-not-delete|marks:TestTheReconcileDecisionTable scan:TestADeletedRecordDoesNotComeBackAfterARepair|15m
20|cr20-settle-by-identities|scan:TestAnUnreadableSessionKeyHoldsOnlyItsSession|15m
20|cr20-no-gate-while-held|scan:TestAnUnreadableSessionKeyHoldsOnlyItsSession|15m
21|cr21-gate-before-held|scan:TestAnUnreadableSessionKeyHoldsOnlyItsSession|15m
21|cr21-ended-before-gates|scan:TestAnUnreadableSessionKeyHoldsOnlyItsSession|15m
21|cr21-settle-first-change|marks:TestTheHeldChangeIsTheUnionOfBothChanges scan:TestAnUnreadableSessionKeyHoldsOnlyItsSession|15m
21|cr21-held-not-recreated|scan:TestAnUnreadableSessionKeyHoldsOnlyItsSession|15m
21|cr21-settle-by-union-alone|marks:TestTheReconcileDecisionTable scan:TestAnUnreadableSessionKeyHoldsOnlyItsSession|15m
22|cr22-no-held-listing|scan:TestEveryHeldMarkerIsSettledOrSwept|15m
23|cr23-no-sweep|scan:TestEveryHeldMarkerIsSettledOrSwept|15m
23|cr23-markheld-outside-batch|scan:TestEveryHeldMarkerIsSettledOrSwept|15m
24|cr24-held-by-purge|store:TestADeleteChecksTheStreamIdentity|15m
24|cr24-held-by-marker|store:TestADeleteChecksTheStreamIdentity|15m
25|cr25-gen-by-wake-key|scan:TestTheGenerationIsWrittenInItsOrder|15m
26|cr26-no-gen-create|scan:TestTheGenerationIsWrittenInItsOrder|15m
27|cr27-reconciled-before-gen|scan:TestTheGenerationIsWrittenInItsOrder|15m
28|cr28-settle-other-gen|scan:TestTheGenerationIsWrittenInItsOrder|15m
28|cr28-ended-left-false|scan:TestTheGenerationIsWrittenInItsOrder|15m
29|cr29-unreadable-as-changed|scan:TestAnUnreadableIdentityHoldsTheReconcile|30m
29|cr29-no-series|scan:TestAnUnreadableIdentityHoldsTheReconcile|30m
30|cr30-purge-no-gen|scan:TestAnUnreadableIdentityHoldsTheReconcile|15m
30|cr30-purge-no-wake|scan:TestAnUnreadableIdentityHoldsTheReconcile|15m
31|cr31-damage-no-gate|scan:TestPartitionZeroCountsOnlyCurrentGates|15m
31|cr31-carry-gate|store:TestATakeoverDropsTheGate|15m
32|cr32-accept-below-f|scan:TestTheReconcileWaitsForItsFence|15m
33|cr33-leader-in-replicas|bus:TestAPagedListingAcceptsOnlyOneSequence|15m
34|cr34-other-partitions|store:TestEveryMarkListingPages|15m
34|cr34-below-own-write|bus:TestAnOwnKeysListingTakesNoPairFence|15m
35|cr35-fence-across-restore|scan:TestANoHeadRefusalNeedsTheLeadersListing scan:TestANoHeadListingDropsItsFenceAtANewIdentity|15m
36|cr36-hold-past-bound|scan:TestTheCheckpointStaysBelowAPendingMark|15m
'

failed=0

check() {
  local bound=$1 pattern=$2
  shift 2
  local began=$SECONDS status=0 log
  log=$(mktemp)
  echo "+ go -C packages/envoy test -tags natslive -p 1 -parallel 1 -count=1 -v -timeout $bound -run ^\\($pattern\\)\\$ $*"
  go -C packages/envoy test -tags natslive -p 1 -parallel 1 -count=1 -v -timeout "$bound" -run "^($pattern)\$" "$@" 2>&1 | tee "$log"
  status=${PIPESTATUS[0]}
  echo "CHECK status=$status elapsed=$((SECONDS-began))s pattern=$pattern"
  if [[ $status != 1 ]]; then
    failed=1
  fi
  local names name
  IFS='|' read -r -a names <<<"$pattern"
  for name in "${names[@]}"; do
    if ! grep -F -- "--- FAIL: $name (" "$log"; then
      echo "MISSING EXPECTED FAIL: $name"
      failed=1
    fi
  done
  rm -- "$log"
}

run() {
  local cr=$1 name=mm-vcopy-$2 tests=$3 bound=$4
  local patch=$controls/$name.patch
  echo "=== CONTROL $name (case CR$cr) at $(date -u +%FT%TZ)"
  echo "+ git apply $patch"
  if ! git apply "$patch"; then
    echo "CONTROL $name: git apply refused the patch"
    failed=1
    return
  fi
  echo "+ git diff --stat"
  git diff --stat
  local names=() pkgs=() t
  for t in $tests; do
    names+=("${t#*:}")
    case ${t%%:*} in
      bus) pkgs+=(./internal/bus/) ;;
      *) pkgs+=("./internal/fanout/${t%%:*}/") ;;
    esac
  done
  local re
  re=$(IFS='|'; echo "${names[*]}")
  mapfile -t pkgs < <(printf '%s\n' "${pkgs[@]}" | sort -u)
  check 20m "$re" "${pkgs[@]}"
  if [[ $cr != - ]]; then
    check "$bound" "TestMarksVCopy15CR$cr" ./internal/fanout/markcheck/
  fi
  echo "+ git apply -R $patch"
  if ! git apply -R "$patch"; then
    exit 2
  fi
  echo "+ git diff --stat (after the reversal)"
  git diff --stat
}

for want in "$@"; do
  while IFS='|' read -r cr control tests bound; do
    [[ -n $control ]] || continue
    if [[ $cr == "$want" || $control == "$want" || ($cr == - && $want == 16 && $control == cr16-forward-before-delete) ]]; then
      run "$cr" "$control" "$tests" "$bound"
    fi
  done <<<"$table"
done
echo "=== DONE at $(date -u +%FT%TZ)"
exit "$failed"
