#!/usr/bin/env bash
# Simulates a round-4 mark_protocol file (contract v84 with INFRA-7055's mechanism version 12) with every hold
# invariant, or with the invariants named after `--`, and writes a readable trace on a violation.
# Usage: sim4.sh <label> <file.qnt> <main module> <seed> <samples> <steps> [-- invariant...]
tools_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
scratch=${tools_dir%/tools}
label=$1 file=$2 main=$3 seed=$4 samples=$5 steps=$6
shift 6
# Every hold invariant. noChargeWithoutMessage is the expected violation and runs on its own.
invariants=(oneSlotPerSession countMatchesRecords countWithinCap recordKeepsItsMail noEndLost
  endNeverAnsweredStale staleEndNeverEndsNewer endFromMarkOwner endKeysBounded boundPerSession boundTotal
  limitCountsCopies chargeHeld settledStoredHoldsCharge chargeHasRecord settledNoOrphanCharge takenAfterApplied
  settledEndTaken olderEndNeverApplied markedHolderAnswers markedHolderKeepsRoles chargeOnce
  roleExpiryAfterAppliedEnd roleMailKeptWhileMarked freezeLeavesNoUncountedRoleMail firstRecordFromNamedOwner
  recordOwnerIsSessionOwner settledCountExact thenItGoes goneSessionFrees operatorEndsAbandonedMark
  settledOwnerMarkHolds settledNoStrayMark cleanupKeepsNewContexts
  noneWaitsHolds decidedOnce flaggedMailKept noActWithoutFlag openKeyIffUnsettled settledNoOwedWrite keyKeptWhileMarked)
if [[ ${1:-} == -- ]]; then
  shift
  invariants=("$@")
fi
mkdir -p "$scratch/traces"
"$tools_dir/q.sh" "$label" run "$file" --main "$main" --invariants "${invariants[@]}" \
  --max-samples "$samples" --max-steps "$steps" --seed "$seed" \
  --out-itf "$scratch/traces/$label.itf.json"
status=$?
if [[ -f $scratch/traces/$label.itf.json && $status -ne 0 ]]; then
  python3 "$tools_dir/trace4.py" "$scratch/traces/$label.itf.json" --full >"$scratch/traces/$label.txt"
fi
exit "$status"
