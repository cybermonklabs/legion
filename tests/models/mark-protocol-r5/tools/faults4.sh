# Round 4's planted faults, one or more for each step of the four parts of INFRA-7055's mechanism (version 12, which
# contract v88 carries; v84 cites version 10): for each, the rule it breaks, the properties the simulator checks (ALL for every hold property), and the
# scripted runs of mark_protocol_test.qnt that must fail in its patched tree (empty: no scripted run tells it apart).
# Sourced by the round-4 scripts.
declare -A why=(
  [m1-1-open-key-after-record]="part 1, M1.1: the record commits without its open key, which is written later with the decision"
  [m1-2-act-before-decision-written]="part 1, M1.2: today's outcome is acted on with no decision written into the record"
  [m1-3-decision-not-followed]="part 1, M1.3: a record with a decision is decided again instead of followed"
  [m1-4-decision-from-watch]="part 1, M1.4: the decision reads the holder's mark from the replica's watch, which lags one write"
  [m1-5-open-key-deleted-at-decision]="part 1, M1.5: the open key goes with today's decision, not with the settle"
  [m1-7-open-read-misses-earlier-keys]="part 1, M1.7: the open-key read misses keys committed before the order"
  [m2-1-none-without-mark-read]="part 2, M2.1: the 'none waits' answer takes N from its watch, with no leader read of the mark"
  [m2-2-order-after-leases]="part 2, M2.2: the answer's order is read when the answer is sent, after the lease reads"
  [m2-3-stored-before-open]="part 2, M2.3: stored messages are read before open keys"
  [m2-4-freeze-ignores-order]="part 2, M2.4: the owner freezes on an answer naming its N whatever the answer's order"
  [m3-1-charge-without-name]="part 3, M3.1: the attempt charges without naming the record (S, m) first (step d skipped)"
  [m3-2-resume-ignores-charge]="part 3, M3.2: a resume at another sequence clears the name without reading limit.S (v67's row 8, R3-H1)"
  [m3-3-release-before-settle]="part 3, M3.3: a receipt writes the key first and settles the record later"
  [m3-4-no-wake-after-charged-store]="part 3, M3.4: no leader read of the holder's mark and no wake after a store under a charge"
  [m3-5-zero-key-deleted-while-marked]="part 3, M3.5: fan-out deletes a zero limit.<sid> while its mark stands (rows 3, 5, 6 before v84)"
  [v84-zero-without-mark-check]="part 3, v84 row 3's exception: a release creates an explicit zero whether or not the mark stands at the record's m"
  [sweep-anchor-at-read-time]="part 4, M4.2: the minute pass anchors at the time of its read, not of its write"
  [m4-1-admit-without-flag]="part 4, M4.1 and M4.5: a send's decision admits under the standing mark without writing its flag"
  [m4-1-replace-flag-without-anchor]="part 4, M4.1 (v10's last change): a flag of another mark is replaced without anchoring its projects"
  [m4-2-holder-change-drops-flag]="part 4, M4.2: a change of holder clears the flag with no anchor"
  [m4-2-sweep-by-sequence]="part 4, M4.2 (v7's rule): the flag names a sequence, so any write of mark.<sid> leaves it stale for the minute pass"
  [m4-3-deadline-ignores-anchor]="part 4, M4.3: the deadline after the flag is the stored time plus 72 hours alone"
  [m4-4-lapsed-path-ignores-unflagged-mark]="part 4, M4.4: the soft claim, reap and presence paths read no mark and act where no flag stands"
  [m4-5-admit-on-flag-alone]="part 4, M4.5: a lease flag of the holder admits under the mark with no leader read showing it standing"
  [m4-6-restore-drops-flags-without-anchor]="part 4, M4.6: after a restore a flag of a missing, ended or other mark is cleared with no anchor"
)
declare -A prop=(
  [m1-1-open-key-after-record]=noneWaitsHolds
  [m1-2-act-before-decision-written]=decidedOnce
  [m1-3-decision-not-followed]=decidedOnce
  [m1-4-decision-from-watch]=noneWaitsHolds
  [m1-5-open-key-deleted-at-decision]=noneWaitsHolds
  [m1-7-open-read-misses-earlier-keys]=noneWaitsHolds
  [m2-1-none-without-mark-read]=ALL
  [m2-2-order-after-leases]=freezeLeavesNoUncountedRoleMail
  [m2-3-stored-before-open]=freezeLeavesNoUncountedRoleMail
  [m2-4-freeze-ignores-order]=freezeLeavesNoUncountedRoleMail
  [m3-1-charge-without-name]=chargeHasRecord
  [m3-2-resume-ignores-charge]=chargeHasRecord
  [m3-3-release-before-settle]=chargeOnce
  [m3-4-no-wake-after-charged-store]=ALL
  [m3-5-zero-key-deleted-while-marked]=keyKeptWhileMarked
  [v84-zero-without-mark-check]=ALL
  [m4-1-admit-without-flag]="roleExpiryAfterAppliedEnd noActWithoutFlag"
  [m4-1-replace-flag-without-anchor]=flaggedMailKept
  [m4-2-holder-change-drops-flag]=flaggedMailKept
  [m4-2-sweep-by-sequence]=roleExpiryAfterAppliedEnd
  [m4-3-deadline-ignores-anchor]=flaggedMailKept
  [m4-4-lapsed-path-ignores-unflagged-mark]=ALL
  [m4-5-admit-on-flag-alone]=ALL
  [m4-6-restore-drops-flags-without-anchor]=flaggedMailKept
  [sweep-anchor-at-read-time]=flaggedMailKept
)
declare -A runs=(
  [m1-1-open-key-after-record]=h3WindowClosedTest
  [m1-2-act-before-decision-written]=decideOnceRaceTest
  [m1-3-decision-not-followed]=decideOnceRaceTest
  [m1-4-decision-from-watch]=laggedUnmarkedSendTest
  [m1-5-open-key-deleted-at-decision]=todayDecisionBeforeMarkTest
  [m1-7-open-read-misses-earlier-keys]=todayDecisionBeforeMarkTest
  [m2-1-none-without-mark-read]=""
  [m2-2-order-after-leases]=lateNoneAnswerTest
  [m2-3-stored-before-open]=openThenStoredOrderTest
  [m2-4-freeze-ignores-order]=lateNoneAnswerTest
  [m3-1-charge-without-name]=storeMarkedRoleMail
  [m3-2-resume-ignores-charge]=h1StoresUnderChargeTest
  [m3-3-release-before-settle]=receiptCrashReleaseTest
  [m3-4-no-wake-after-charged-store]=roleMailWakeTest
  [m3-5-zero-key-deleted-while-marked]=twoAttemptsChargeOnceTest
  [v84-zero-without-mark-check]=""
  [m4-1-admit-without-flag]=admitWritesFlagTest
  [m4-1-replace-flag-without-anchor]=twoMarksDifferentProjectsTest
  [m4-2-holder-change-drops-flag]=hardClaimKeepsChargeTest
  [m4-2-sweep-by-sequence]=sameNRetryRewritesMarkTest
  [m4-3-deadline-ignores-anchor]=endAnchorKeepsTest
  [m4-4-lapsed-path-ignores-unflagged-mark]=presenceWritesFlagTest
  [m4-5-admit-on-flag-alone]=""
  [m4-6-restore-drops-flags-without-anchor]=restoreRereadTest
  # Its scripted run, cxSweepReadTimeAssertion, is in mark_protocol_r4b_test.qnt (tools/r4b-faultruns.sh).
  [sweep-anchor-at-read-time]=""
)
model_dir=tests/models/mark-protocol-r4
