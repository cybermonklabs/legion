#!/bin/bash
WS=/legion/scratch/tmp/ws-rs
C=/legion/scratch/tmp/rs-ctl4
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

REFUSED=TestARefusedSyncPutHoldsOnlyTheBoundaryWhoseWaitSurvivesATakeover

mk rebuild-complete-at-checkpoint "Control rebuild-complete-at-checkpoint of fanout-v-engine's restore case: the rebuild's boundary is its
start, the checkpoint mapped through the chain, not ENVOY_NOTIFICATIONS' tail, so the sources past the
checkpoint, and a registration committed above it, are decided after rebuild_complete.
It must fail TestALaggingOwnersRebuildRunsToTheStreamsTailBeforeRebuildComplete and
TestARegistrationAboveTheCheckpointGetsItsMarkerBeforeRebuildComplete:
  $T -timeout 600s -run '^(TestALaggingOwnersRebuildRunsToTheStreamsTailBeforeRebuildComplete|TestARegistrationAboveTheCheckpointGetsItsMarkerBeforeRebuildComplete)\$' ./internal/fanout/store/" \
  $F/store/recovery.go $C/rcc.go

mk boundary-without-landing-wait "Control boundary-without-landing-wait of the restore boundary: the rebuild reads ENVOY_NOTIFICATIONS'
last sequence as its boundary without waiting for the values envoy_context_records held to land, so a
registration committed before the restore and landed late is decided after rebuild_complete.
It must fail TestTheRestoreBoundaryWaitsForTheBucketsValuesToLandAndCopiesMeanwhile:
  $T -timeout 900s -run '^TestTheRestoreBoundaryWaitsForTheBucketsValuesToLandAndCopiesMeanwhile\$' ./internal/fanout/store/" \
  $F/store/recovery.go $C/bwl.go

mk holds-copies-on-landing "Control holds-copies-on-landing of the restore boundary: while its boundary waits for the bucket's
values to land, a put of h.sync the grant refuses included, the rebuild hands no source, so the
partition copies nothing during the wait.
It must fail TestTheRestoreBoundaryWaitsForTheBucketsValuesToLandAndCopiesMeanwhile and $REFUSED,
the second at its own wait for the copy of s2:
  $T -timeout 900s -run '^(TestTheRestoreBoundaryWaitsForTheBucketsValuesToLandAndCopiesMeanwhile|$REFUSED)\$' ./internal/fanout/store/" \
  $F/store/recovery.go $C/hcl.go

mk context-left-out "Control context-left-out of fanout-v-engine's restore case: rebuild_complete goes only into the
mailboxes registered when the rebuild started, so a context first registered above the checkpoint and
at or below the boundary gets none.
It must fail TestAContextFirstRegisteredAfterARestoreGetsRebuildComplete:
  $T -timeout 600s -run '^TestAContextFirstRegisteredAfterARestoreGetsRebuildComplete\$' ./internal/fanout/store/" \
  $F/store/recovery.go $C/clo.go

mk moved-as-restore "Control moved-as-restore of fanout-v-engine: fan-out takes a stream whose Created changed since its
first read of it for a restore, so the containment cut's move of ENVOY_MAILBOXES into its own
account, which keeps its envoy_stream_id and sequences but not its Created, makes the live owner
recover in place and write stream_replaced and rebuild_complete markers (mv).
It must fail TestTheContainmentCutsMovesAreNoRestore in both arms:
  $T -timeout 240s -run '^TestTheContainmentCutsMovesAreNoRestore\$' ./internal/fanout/scan/ ./internal/fanout/router/" \
  $F/store/recovery.go $C/mar.go

mk no-retention-after-owner-key "Control no-retention-after-owner-key of fanout-v-engine: a takeover reads the retention floor, ENVOY_NOTIFICATIONS'
first sequence, with its opening reads before its write of the owner key, not at its recovery after it, so a
source that leaves by age between that write and the recovery gets no retention marker, and the owner stops
at it once a later delivery skips it (store.ErrLeftByAge).
It must fail TestATakeoverAfterTheCopyFenceAgedOutCopiesOrMarksEachSourceAboveTheCheckpoint in the
scan arm. The router arm's run of that test passes under it: that arm's read-once owner stores a
retention marker for a routed source gone from ENVOY_NOTIFICATIONS (scan.Partition.TakeGone), with
no use of the recovery's floor, so no router-arm test holds this rule:
  $T -timeout 600s -run '^TestATakeoverAfterTheCopyFenceAgedOutCopiesOrMarksEachSourceAboveTheCheckpoint\$' ./internal/fanout/scan/" \
  $F/store/contender.go $C/nra-contender.go $F/store/owner.go $C/nra-owner.go $F/store/recovery.go $C/nra.go

mk resume-after-kept-through "Control resume-after-kept-through of fanout-v-engine's live in-place recovery: an owner that keeps an
open rebuild resumes it after the checkpoint's position under its identity, which a commit during a
rebuild in place sets to the source the owner had reached, not after the rebuild's own progress, so
the takeover skips the sources the rebuild had not yet rebuilt.
It must fail the two rows of TestACommitDuringARebuildInPlaceKeepsTheRestoreOwed whose owner stops:
  $T -timeout 900s -run '^TestACommitDuringARebuildInPlaceKeepsTheRestoreOwed\$' ./internal/fanout/store/" \
  $F/store/recovery.go $C/rak.go

mk landing-wait-restarts-at-takeover "Control landing-wait-restarts-at-takeover of the landing wait: an owner that keeps or replaces an
open rebuild whose boundary is unread counts the boundary's wait from its own recovery's read, not
from the stored wait_since, so a takeover restarts envoy_fanout_landing_wait_seconds{wait=\"boundary\"}.
It must fail $REFUSED at the takeover:
  $T -timeout 600s -run '^$REFUSED\$' ./internal/fanout/store/" \
  $F/store/recovery.go $C/wrt.go

mk sync-not-resent-after-refusal "Control sync-not-resent-after-refusal of the landing rule (f-resolver parts 9 and 10): a put of h.sync
the stream or the grant refused, or that had no answer, is never sent again, so an owner whose
landing no read proves waits for ever. Each row fails at its own wait for the put sent again.
It must fail TestAHeadValueLandsOnlyByTheLandingRule and $REFUSED:
  $T -timeout 900s -run '^(TestAHeadValueLandsOnlyByTheLandingRule|$REFUSED)\$' ./internal/fanout/store/" \
  $F/store/heads.go $C/snr.go

mk activation-commits-nothing-until-rebuild-ends "Control activation-commits-nothing-until-rebuild-ends of the restore boundary: an owner commits
nothing while its rebuild runs, so an activation whose boundary waits keeps the checkpoint at the
position before the restore on both arms.
It must fail both rows of TestAnActivationCommitsEachSecondWhileItsBoundaryWaits:
  $T -timeout 900s -run '^TestAnActivationCommitsEachSecondWhileItsBoundaryWaits\$' ./internal/fanout/store/" \
  $F/scan/partition.go $C/acn.go

mk boundary-in-memory-only "Control boundary-in-memory-only of fanout-v-engine's restart case: the owner keeps the rebuild its
recovery decided in memory alone and stores none of it in the checkpoint, so the partition's next
owner decides the boundary again and takes a source stored after the first boundary's read into
the rebuild, or owes no rebuild at all.
It must fail TestTheNextOwnerKeepsTheStoredBoundaryAndOwedMarkers:
  $T -timeout 900s -run '^TestTheNextOwnerKeepsTheStoredBoundaryAndOwedMarkers\$' ./internal/fanout/store/" \
  $F/scan/partition.go $C/bmo.go

mk checkpoint-past-waiting "Control checkpoint-past-waiting of fanout-v-soft-limit: the scan arm moves its checkpoint to the
last source it decided, past the first unsettled one, so the checkpoint passes sources whose copies
a full stream refused.
It must fail TestOnceCapacityReturnsEveryWriteStoresInSourceOrder:
  $T -run '^TestOnceCapacityReturnsEveryWriteStoresInSourceOrder\$' ./internal/fanout/scan/" \
  $F/scan/partition.go $C/cpw.go

mk boundary-stored-at-next-commit "Control boundary-stored-at-next-commit of fanout-v-engine's restart case: the rebuild's boundary
reaches the partition's checkpoint only with the owner's next commit, not before the first
rebuild_complete, so a successor of an owner that stops between the two reads a later boundary and
writes rebuild_complete at it, into a context registered after the first boundary.
It must fail the row a_takeover_after_rebuild_complete_before_any_commit_step of
TestTheNextOwnerKeepsTheStoredBoundaryAndOwedMarkers:
  $T -timeout 900s -run '^TestTheNextOwnerKeepsTheStoredBoundaryAndOwedMarkers\$' ./internal/fanout/store/" \
  $F/scan/partition.go $C/bsn.go

mk landing-wait-no-gauge "Control landing-wait-no-gauge of the landing wait: the owner exports no
envoy_fanout_landing_wait_seconds, so a boundary wait past 300 s reads 0.
It must fail $REFUSED at its wait for A's series to pass 300:
  $T -timeout 300s -run '^$REFUSED\$' ./internal/fanout/store/" \
  $F/scan/partition.go $C/ngg.go

mk landing-wait-no-alert "Control landing-wait-no-alert of the landing wait: no rule reads envoy_fanout_landing_wait_seconds,
so a wait past 300 s fires nothing.
It must fail TestEveryRuleHasARuleTestThatFiresAndOneThatDoesNot, whose rule tests list the alert:
  GOWORK=off go -C packages/envoy/alerts/check test -count=1 -run '^TestEveryRuleHasARuleTestThatFiresAndOneThatDoesNot\$' ." \
  packages/envoy/alerts/delivery.rules.yaml $C/rules.yaml packages/envoy/alerts/delivery.rules.rendered.yaml $C/rendered.yaml

echo "### done"
