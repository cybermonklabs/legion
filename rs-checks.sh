#!/bin/bash
WS=/legion/scratch/tmp/ws-rs
LOCK=/legion/scratch/tmp/impl8633s.xL862g/build.lock
D=packages/envoy/internal/fanout/controls
cd "$WS" || exit 2
unset GOFLAGS

NEW='TestEligibilityCopyStampsAndRebuildUseTheResolversPair|TestAMarkerAtANewPairStartsTheContextAtThatPair|TestALostHeadStoresNoMarker|TestAnUnknownContextStoresOneContextUnknownMarkerInEachMailboxForEachLoss|TestARestoredIdentityMarksEveryContextWhoseHeadHoldsARecord|TestTheHeadAdapterGivesARegisteredHeadTheResolversResult'
OLD='TestTheRuleInForceDecidesEachCase|TestTheFollowStateAtAnEarlierPositionIsReadFromTheHeadRecordsAfterIt|TestAQuietFollowAppliesWithNoLaterTraffic|TestEveryFanoutWriteKindHasItsIdFormAndCondition|TestEachCopyCarriesTheSessionContextsOfItsSourceAndNoMarkerDoes|TestEachAppliedRegistrationAppendsOneRegistrationMarker|TestARetriedRegistrationWritesNoSecondMarker'
OLD+='|TestEverySharedSourceVectorReadsThroughTheHeadAdapter|TestAHeadKeyThatAnswersNoMessageIsAbsentOnlyByItsStreamsInformationAtTheHeadsRevision|TestAHeadKeyItsStreamListsIsReadAgainAndIsUnavailableWhenItStillAnswersNoMessage|TestAHeadKeyWhoseStreamListsItsDeleteOrPurgeMarkerIsAbsentWithNoAlert|TestTheHeadReadsAreEveryHeadKeyOfTheOwnersPartition|TestAHeadValueLandsOnlyByTheLandingRule'
OLD+='|TestASourcedTransferHeadBackfillsItsAcceptedTopics|TestASourcedTransferHeadWaitsForEveryAcceptedTopicText|TestAConfirmationWhoseConnectionEndsMidAttemptFailsWithErrConnectionEnded|TestAnOwnerWithNoPinnedConnectionConfirmsNothing|TestEveryHeadKeyWriteCarriesOnlyItsCondition|TestAnUnconfirmedRegistrationsConfirmationCarriesTheWitness|TestAConfirmedRegistrationGetsAWitnessRecordThatChangesNothingElse|TestTheOwnerConfirmsARegistrationBeforeItAppliesIt|TestASettleThatReadsNoMessageConfirmsAbsenceThroughTheGuard'
OLD+='|TestARebuildReadThatAnswersNoMessageStoresNoRebuildComplete|TestARestoredMailboxStartsBelowItsDiscardedTip'
OLD+='|TestAMailboxRestoreOlderThanTheCheckpointRebuildsEveryMissingCopyThenRebuildComplete|TestASourceStreamRestoreRebuildsFromTheMappedPosition|TestAnEnvoyFanoutRestoreRebuildsFromTheRestoredCheckpoint|TestAContenderAfterAnEnvoyFanoutRestoreTakesATermAboveEveryFence|TestARebuiltCopyOfAnIdlessSourceKeepsItsDigestAndCopyIdAcrossARestore|TestALaneMessageDeliveredTwiceCarriesOneDigest|TestALiveOwnerRebuildsInPlaceToTheSourceItReachedAfterARestore|TestAPausedFormerHolderStopsAtARestoreThatPutsItsMailboxFenceBack|TestALiveOwnerStopsAtARestoreThatTakesItsOwnerKeyBack|TestACommitDuringARebuildInPlaceKeepsTheRestoreOwed|TestARestartedOwnerRebuildsToItsCheckpointAndCopiesTheRestAsUsual|TestANotificationsRestoreEndsTheRebuildNoHigherThanRestoredThrough|TestANewSourceIdentityReusesNoCheckpointAndMarksTheGap|TestRetentionPastTheCheckpointPutsARetentionMarkerBeforeLaterCopies|TestRetentionIsDecidedByTheFirstSequenceAndNeverByANoMessageRead|TestALinkedRestoreRebuildsARetainedFamilySourceAboveTheCut|TestARestoredThroughBelowTheCutRoutesOnlyNewFamilySources|TestALiveNotificationsRestoreMapsTheCheckpointAndDoesNotAcknowledgeReusedSequences|TestAScanOwnerDropsThePulledDeliveriesOfAReplacedNotificationsStream|TestAForcedRestartRecopiesEveryEligibleSourceAboveTheCheckpoint'
OLD+='|TestEveryHeadOfARestoreIntoTheStoreAccountIsARecordOfItsEpoch|TestAnOwnerHoldsAHeadWhoseKeyItsStreamListsButDoesNotHandOver|TestTheScanArmCopiesEveryEligibleSourceOnceInOrderAcrossATakeover|TestThePartitionCopiesNothingPastAnUnstoredConfirmation'

echo "### remote batch: new and existing tests by name"
bash /legion/scratch/tmp/impl8633s.xL862g/remote-go-test.sh "$WS" "$TMPDIR/rs-green" -tags natslive -count=1 -timeout 2400s -v -run "^(${NEW}|${OLD})\$" ./internal/fanout/protocol/ ./internal/fanout/store/ ./internal/fanout/scan/
echo "remote exit $(cat $TMPDIR/rs-green.exit)"

echo "### red adapter test, Resolve stubbed"
printf '{"Replace":{"%s":"%s"}}' "$WS/packages/envoy/internal/fanout/store/heads.go" "$TMPDIR/rs-heads-stub.go" > "$TMPDIR/rs-adapter.json"
flock -o -w 3600 $LOCK go -C packages/envoy test -overlay "$TMPDIR/rs-adapter.json" -tags natslive -count=1 -timeout 300s -run '^TestTheHeadAdapterGivesARegisteredHeadTheResolversResult$' ./internal/fanout/store/ 2>&1 | grep -E '^(\s*--- |\s+[a-z_]+_live_test.go:|ok|FAIL|panic)' | cut -c1-300 | head -20

echo "### controls by their own commands"
for c in raw-cut-override new-pair-marker-ignored marker-on-lost-head context-unknown-copy-id-per-attempt restore-marks-applied-only \
	head-without-source-check stale-loss-as-kept derived-msg-id rebuild-from-checkpoint boundary-above-restored-through confirmation-omits-expected-revision copy-past-unstored-confirmation; do
	T=$(mktemp -d)
	p="$WS/$D/$c.patch"
	echo "##### $c"
	git apply --check "$p" || { echo "APPLY-CHECK FAILED"; rm -rf "$T"; continue; }
	files=$(grep '^+++ b/' "$p" | sed 's|^+++ b/||')
	sep=""
	{
		printf '{"Replace":{'
		for f in $files; do
			mkdir -p "$T/tree/$(dirname "$f")"
			cp "$WS/$f" "$T/tree/$f"
			printf '%s"%s":"%s"' "$sep" "$WS/$f" "$T/tree/$f"
			sep=","
		done
		printf '}}'
	} > "$T/overlay.json"
	(cd "$T/tree" && patch -s -p1 < "$p") || echo "PATCH FAILED"
	grep '^  go -C packages/envoy test' "$p" | while read -r cmd; do
		cmd=${cmd/ test / test -overlay $T/overlay.json }
		echo "=== ${cmd/-overlay $T\/overlay.json /}"
		eval "flock -o -w 3600 $LOCK $cmd" 2>&1 | grep -E '^(--- FAIL|FAIL|ok|panic: test timed out)' | head -8
	done
	rm -rf "$T"
done

echo "### git apply --check on every control"
n=0
for p in $D/*.patch; do
	n=$((n + 1))
	git apply --check "$p" > /dev/null 2>&1 || echo "FAILS $p"
done
echo "checked $n patches"
echo "### done"
