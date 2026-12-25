#!/bin/bash
WS=/legion/scratch/tmp/ws-rs
C=/legion/scratch/tmp/rs-ctl3
D=$WS/packages/envoy/internal/fanout/controls
F=packages/envoy/internal/fanout
T="go -C packages/envoy test -tags natslive -count=1"
cd "$WS" || exit 2

diffof() {
  diff -u --label "a/$1" --label "b/$1" "$WS/$1" "$2"
}

mk() {
  local name=$1 header=$2
  shift 2
  {
    printf '%s\n\n' "$header"
    while [ $# -gt 0 ]; do
      diffof "$1" "$2"
      shift 2
    done
  } > "$D/$name.patch"
  git apply --check "$D/$name.patch" && echo "apply-ok $name" || echo "APPLY-FAILS $name"
}

mk rebuild-complete-at-checkpoint "Control rebuild-complete-at-checkpoint of fanout-v-engine's restore case: the rebuild's boundary is its
start, the checkpoint mapped through the chain, not ENVOY_NOTIFICATIONS' tail, so the sources past the
checkpoint, and a registration committed above it, are decided after rebuild_complete.
It must fail TestALaggingOwnersRebuildRunsToTheStreamsTailBeforeRebuildComplete and
TestARegistrationAboveTheCheckpointGetsItsMarkerBeforeRebuildComplete:
  $T -timeout 600s -run '^(TestALaggingOwnersRebuildRunsToTheStreamsTailBeforeRebuildComplete|TestARegistrationAboveTheCheckpointGetsItsMarkerBeforeRebuildComplete)\$' ./internal/fanout/store/" \
  $F/store/recovery.go $C/rcc.go

mk rebuild-complete-at-reached "Control rebuild-complete-at-reached of fanout-v-engine's live in-place recovery: the rebuild in place
ends at the source the owner had reached, its committed checkpoint, so a source stored before the
recovery and past that source is copied after rebuild_complete.
It must fail TestALiveOwnerRebuildsInPlaceThroughTheStreamsTailAfterARestore:
  $T -timeout 600s -run '^TestALiveOwnerRebuildsInPlaceThroughTheStreamsTailAfterARestore\$' ./internal/fanout/store/" \
  $F/store/recovery.go $C/rcr.go

mk boundary-in-memory-only "Control boundary-in-memory-only of fanout-v-engine's restart case: the owner keeps the rebuild its
recovery decided in memory alone and stores none of it in the checkpoint, so the partition's next
owner decides the boundary again and takes a source stored after the first boundary's read into
the rebuild, or owes no rebuild at all.
It must fail TestTheNextOwnerKeepsTheStoredBoundaryAndOwedMarkers:
  $T -timeout 900s -run '^TestTheNextOwnerKeepsTheStoredBoundaryAndOwedMarkers\$' ./internal/fanout/store/" \
  $F/scan/partition.go $C/bmo.go

mk context-left-out "Control context-left-out of fanout-v-engine's restore case: rebuild_complete goes only into the
mailboxes registered when the rebuild started, so a context first registered above the checkpoint and
at or below the boundary gets none.
It must fail TestAContextFirstRegisteredAfterARestoreGetsRebuildComplete:
  $T -timeout 600s -run '^TestAContextFirstRegisteredAfterARestoreGetsRebuildComplete\$' ./internal/fanout/store/" \
  $F/store/recovery.go $C/clo.go

mk earlier-restore-complete-after-second-restore "Control earlier-restore-complete-after-second-restore of fanout-v-engine's second restore: every
restore on a stream's path owes its rebuild_complete, so after a second restore the first restore's
rebuild_complete is still written.
It must fail TestASecondRestoreBeforeTheBoundaryReplacesTheOpenRebuild:
  $T -timeout 600s -run '^TestASecondRestoreBeforeTheBoundaryReplacesTheOpenRebuild\$' ./internal/fanout/store/" \
  $F/store/recovery.go $C/erc.go

mk keeps-first-record "Control keeps-first-record of the open rebuild: a stored open rebuild stands whatever restore the
recovery owes now, so a later restore after the partition passed the first record's boundary, while
the record was kept, owes the first restore's rebuild_complete again and not its own.
It must fail TestALaterRestoreReplacesAnOpenRebuildKeptPastItsBoundary:
  $T -timeout 600s -run '^TestALaterRestoreReplacesAnOpenRebuildKeptPastItsBoundary\$' ./internal/fanout/store/" \
  $F/store/recovery.go $C/kfr.go

mk boundary-without-landing-wait "Control boundary-without-landing-wait of the restore boundary: the rebuild reads ENVOY_NOTIFICATIONS'
last sequence as its boundary without waiting for the values envoy_context_records held to land, so a
registration committed before the restore and landed late is decided after rebuild_complete.
It must fail TestTheRestoreBoundaryWaitsForTheBucketsValuesToLandAndCopiesMeanwhile:
  $T -timeout 900s -run '^TestTheRestoreBoundaryWaitsForTheBucketsValuesToLandAndCopiesMeanwhile\$' ./internal/fanout/store/" \
  $F/store/recovery.go $C/bwl.go

mk holds-copies-on-landing "Control holds-copies-on-landing of the restore boundary: while its boundary waits for the bucket's
values to land, the rebuild hands no source, so the partition copies nothing during the wait.
It must fail TestTheRestoreBoundaryWaitsForTheBucketsValuesToLandAndCopiesMeanwhile:
  $T -timeout 900s -run '^TestTheRestoreBoundaryWaitsForTheBucketsValuesToLandAndCopiesMeanwhile\$' ./internal/fanout/store/" \
  $F/store/recovery.go $C/hcl.go

mk activation-commits-nothing-until-rebuild-ends "Control activation-commits-nothing-until-rebuild-ends of the restore boundary: an owner commits
nothing while its rebuild runs, so an activation whose boundary waits keeps the checkpoint at the
position before the restore on both arms.
It must fail both rows of TestAnActivationCommitsEachSecondWhileItsBoundaryWaits:
  $T -timeout 900s -run '^TestAnActivationCommitsEachSecondWhileItsBoundaryWaits\$' ./internal/fanout/store/" \
  $F/scan/partition.go $C/acn.go

mk boundary-above-restored-through "Control boundary-above-restored-through of fanout-v-engine: after a restore of ENVOY_NOTIFICATIONS
the rebuild starts at the checkpoint's sequence, above restored_through, so it never decides the
new sources that took the lost ones' sequences again from the restored tail.
It must fail TestANotificationsRestoreRebuildsTheNewSourcesBeforeRebuildComplete:
  $T -run '^TestANotificationsRestoreRebuildsTheNewSourcesBeforeRebuildComplete\$' ./internal/fanout/store/" \
  $F/store/recovery.go $C/bart.go

mk checkpoint-past-waiting "Control checkpoint-past-waiting of fanout-v-soft-limit: the scan arm moves its checkpoint to the
last source it decided, past the first unsettled one, so the checkpoint passes sources whose copies
a full stream refused.
It must fail TestOnceCapacityReturnsEveryWriteStoresInSourceOrder:
  $T -run '^TestOnceCapacityReturnsEveryWriteStoresInSourceOrder\$' ./internal/fanout/scan/" \
  $F/scan/partition.go $C/cpw.go

mk earlier-epoch-record-lands-value "Control earlier-epoch-record-lands-value of the landing rule (f-resolver part 9): a record of an
epoch before the bucket's latest restore counts toward a value's landing, though that restore
reused the bucket's revisions, so an earlier epoch's record of a higher revision lands a value the
source has not stored.
It must fail TestAHeadValueLandsOnlyByTheLandingRule:
  $T -timeout 600s -run '^TestAHeadValueLandsOnlyByTheLandingRule\$' ./internal/fanout/store/" \
  $F/store/heads.go $C/eel.go

mk omitted-source-decided "Control omitted-source-decided: the owner's decide has no skip for a source the omitted-source seam
(scan.Config.Omit) selects, so the core decides it and it is copied and counted as any other.
It must fail the \"a selected source\" part of the seam's test in both arms:
  $T -timeout 600s -run '^TestAnOmittedSourceIsCopiedNowhereAndTheCheckpointPassesIt\$/^a_selected_source\$' ./internal/fanout/scan/
  $T -timeout 600s -run '^TestAnOmittedSourceIsCopiedNowhereAndBothCheckpointsPassIt\$/^a_selected_source\$' ./internal/fanout/router/" \
  $F/scan/partition.go $C/osd.go

mk rebuild-ends-at-no-message "Control rebuild-ends-at-no-message of fanout-v-engine, case (dl4): the rebuild takes a read at or
below its restore boundary that answers no message as the end of the sources, passes the boundary
and stores rebuild_complete, so a rebuild whose read a deposed leader or a failed load answers
never rebuilds the copies the restored mailbox stream lacks.
It must fail TestARebuildReadThatAnswersNoMessageStoresNoRebuildComplete:
  $T -run '^TestARebuildReadThatAnswersNoMessageStoresNoRebuildComplete\$' ./internal/fanout/store/" \
  $F/store/recovery.go $C/renm.go

mk rebuild-from-checkpoint "Control rebuild-from-checkpoint of fanout-v-engine: after a restore of ENVOY_MAILBOXES from a
snapshot older than the checkpoint, the rebuild starts at the checkpoint, which is newer than the
restored stream, so the copies the snapshot lacks are never rebuilt.
It must fail TestAMailboxRestoreOlderThanTheCheckpointRebuildsEveryMissingCopyThenRebuildComplete:
  $T -run '^TestAMailboxRestoreOlderThanTheCheckpointRebuildsEveryMissingCopyThenRebuildComplete\$' ./internal/fanout/store/" \
  $F/store/recovery.go $C/rfc.go

mk rebuild-from-newer-checkpoint "Control rebuild-from-newer-checkpoint of fanout-v-bench-replay: after a restore of
ENVOY_MAILBOXES, the rebuild starts from the partition's checkpoint, which is newer than the restored
mailbox stream, so the copies the restored stream lacks are never rebuilt.
It must fail a restore-profile trace of each arm, TestTheScanArmAgreesWithTheDeliveryPromiseModel
and TestTheRouterArmAgreesWithTheDeliveryPromiseModel:
  $T -run '^(TestTheScanArmAgreesWithTheDeliveryPromiseModel|TestTheRouterArmAgreesWithTheDeliveryPromiseModel)\$' ./internal/fanout/replay/" \
  $F/store/recovery.go $C/rfn.go

mk takeover-reverses-fence-installs "Control takeover-reverses-fence-installs of fanout-v-bench-run: both arms install the
mailbox fence before the copy fence. Each install can succeed, but the takeover trace
must reject their reversed dependency order.
It must fail TestEveryPartitionOfALostReplicaResumesWithinFifteenSeconds:
  $T -run '^TestEveryPartitionOfALostReplicaResumesWithinFifteenSeconds\$' ./internal/fanout/scan/
  $T -run '^TestEveryPartitionOfALostReplicaResumesWithinFifteenSeconds\$' ./internal/fanout/router/" \
  $F/scan/partition.go $C/trf.go $F/router/owner.go $C/trfr.go
mk stop-on-refusal "Control stop-on-refusal of fanout-v-eligibility, case (f2): the owner takes the refusal of its
confirmation on the registration's revision as an error, and the partition stops, rather than
reading the head key again, where a catch-up reader's confirmation came first.
It must fail TestARefusedConfirmationReadsTheHeadKeyAgainAndAppliesOnce:
  $T -run '^TestARefusedConfirmationReadsTheHeadKeyAgainAndAppliesOnce\$' ./internal/fanout/store/" \
  $F/store/confirm.go $C/sorc.go $F/scan/partition.go $C/sor.go
echo "### done"
