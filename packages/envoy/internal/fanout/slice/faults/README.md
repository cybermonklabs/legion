# Slice controls

Each patch breaks one rule of this package.
Apply it to a private repository copy with `patch --batch --forward --fuzz=0 -p1`, then run `go test -tags natslive ./internal/fanout/slice/` from `packages/envoy`.
Each must fail in the case named below; the release source contains no fault switch.

`adopt-older-row.patch` takes the fields of an older stored row into memory.
`TestARunningOwnerWritesItsWholeRowBackOverAnOlderOne` must fail: the row goes back to an earlier copy.

`older-row-no-alert.patch` writes an older row over without counting or logging it.
`TestARunningOwnerWritesItsWholeRowBackOverAnOlderOne` must fail on the count.

`running-owner-number-only.patch` puts only the copy numbers back into an older row.
`TestARunningOwnerWritesItsWholeRowBackOverAnOlderOne` must fail: the change, the removal and the owed ready note are lost.

`running-owner-restores-stale-revision.patch` repeats the refused write on the old revision.
`TestARunningOwnerWritesItsWholeRowBackOverAnOlderOne` must fail on the condition of the write.

`row-before-copy.patch` writes a row that names a copy without an answer.
`TestEveryMessageIsCopiedOnceThenItsRowThenThePlace` must fail while the copy is held.

`read-before-fence.patch` claims the slice after it has read the place, rows and marks.
`TestAFormerOwnerStoresNothingThatTheNewOneHasNotRead` must fail: the former owner stores a mark that the new one never sees.

`marks-after-copy.patch` takes up the standing marks a second after the start.
`TestOwedMailOfATakenSliceGoesBeforeLaterMail` must fail: later mail goes first.

`place-passes-during-hold.patch` lets the mailbox place follow the slice's own copies during the hold.
`TestTheMailboxPlaceStaysAtWhatTheNewOwnerHasRead` must fail: a later owner would never find the former owner's late copy.

`no-takeover-row-read.patch` skips the read of the newest copy where a row stands.
`TestANewOwnerReadsEachRowsNewestCopyOnceBeforeItsFirstWrite` must fail on the counted reads.

`row-reads-before-copies.patch` puts the reads of all sessions in one lane.
`TestQuietRowsDoNotHoldUpOtherSessions` must fail: a live session's copy waits for a hundred quiet rows.

`copied-judged-before-b.patch` judges whether a message is copied before it reads the newest copy.
`TestACopyThatLandsAfterTheTakeoversReadingIsNotWrittenAgain` must fail: the message is copied twice.

`ended-copy-own-condition.patch` tells the copy writer only the ended copy's own number, never the lower one that the mailboxes name.
`TestASessionWhoseNewestCopyEndedGetsItsNextOne` must fail: the session never gets another copy.

`first-list-starts-at-zero.patch` starts the first row of a session at copy zero, whatever its mailbox holds.
`TestAFirstRowAfterALostBucketKeepsTheUnreadCopiesInTheChain` must fail: the session never hears of the unread copies that ended.

`written-back-as-new.patch` ignores the first writing that a renewed list names.
`TestAListWrittenBackAfterALogLossTellsTheLostRow` must fail: the session's lost mail stays untold.

`sign-stops-own-slice.patch` reads only its own slice's note.
`TestANoteOfAnotherSliceStopsThisOneUntilItIsGone` must fail.

`stop-without-reason.patch` stands still without saying why.
`TestANoteOfAnotherSliceStopsThisOneUntilItIsGone` must fail.

`damaged-copy-no-gap.patch` goes on past a damaged copy without a gap.
`TestADamagedNewestCopyGivesItsSessionAGapAndStopsNoSlice` must fail.

`write-during-tail-check.patch` writes other sessions' copies while a copy number lies above the mailboxes.
`TestACopyNumberAboveTheMailboxesStopsTheSliceUntilTheyReachIt` must fail.

`aged-mark-without-look.patch` passes a mark's missing mail without a look.
`TestOwedMailThatIsGoneIsPassedOnlyAfterALookWithoutASign` must fail.

`redraw-on-bucket-loss.patch` draws a new value although a copy names the present one.
`TestALostBucketKeepsTheValuesThatItsCopiesName` must fail.

`adopt-other-stream-value.patch` adopts the value that a copy of an earlier stream names.
`TestALostBucketKeepsTheValuesThatItsCopiesName` must fail.

`rebuild-unproven-through.patch` counts the store as proven up to its end after a rebuild.
`TestALostBucketKeepsTheValuesThatItsCopiesName` must fail.

`no-draw-after-recovery.patch` keeps both loss values after a recovery.
`TestARecoveryDrawsBothValuesAndMakesLostCopiesAgain` must fail.

`recovery-keeps-stream-id.patch` writes the drawn value under the earlier stream.
`TestARecoveryDrawsBothValuesAndMakesLostCopiesAgain` must fail.

`draw-without-through.patch` draws without the proven number.
`TestARecoveryDrawsBothValuesAndMakesLostCopiesAgain` must fail.

`through-at-clearing.patch` takes the store's present end as proven.
`TestARecoveryDrawsBothValuesAndMakesLostCopiesAgain` must fail.

`at-72h-before-draw.patch` counts the time back from the draw.
`TestARecoveryWithNothingLeftCountsItsTimeFromThePlaces` must fail.

`at-from-place-key-time.patch` takes the log's time for the mailboxes.
`TestARecoveryWithNothingLeftCountsItsTimeFromThePlaces` must fail.

`mailbox-resume-kept.patch` ignores the mailboxes' proven time.
`TestARecoveryDrawsBothValuesAndMakesLostCopiesAgain` must fail.

`later-resume-wins.patch` takes the later of the two resume points.
`TestARecoveryDrawsBothValuesAndMakesLostCopiesAgain` must fail.

`log-later-resume-wins.patch` goes on from the slice's own later place.
`TestTheLowerResumePointOfTheTwoKeysWins` must fail.

`log-place-kept.patch` keeps the place's number under the new identity.
`TestTheLowerResumePointOfTheTwoKeysWins` must fail.

`recovery-keeps-represented-log.patch` keeps the old message that the mailbox place represents.
`TestARecoveryDrawsBothValuesAndMakesLostCopiesAgain` must fail.

`mark-kept-above-through.patch` keeps a mark's position above the proven number.
`TestARecoveryDrawsBothValuesAndMakesLostCopiesAgain` must fail.

`literal-old-mark-position.patch` reads an earlier identity's mark as it stands.
`TestARecoveryDrawsBothValuesAndMakesLostCopiesAgain` must fail.

`empty-row-always-new.patch` takes a session without a row for a new one.
`TestAListWrittenBackAfterALogLossTellsTheLostRow` must fail.

`alarm-keeps-row-list.patch` judges mail by the older list that a row names.
`TestAnOldRowDoesNotChooseTheListOfLaterMail` must fail.

`running-look-clears-sign.patch` lets a look that began before a sign was found end the stop.
`TestASignStopsTheSliceWhileItsNoteIsNotStoredYet` must fail.

`row-lost-keeps-mark.patch` forgets, at the gap `row_lost`, the message of the copy below it.
`TestALostRowTakesTheNumberOfACopyThatLandedLate` must fail for both of its sessions.

`row-lost-told-again.patch` looks for a former owner's `row_lost` at the newest entry alone.
`TestALostRowThatStandsBelowAWordOrAnotherGapIsToldOnce` must fail: the session gets that gap twice.

`numbered-gap-ends-the-look.patch` looks for that gap no further than to the newest gap with a number.
`TestALostRowThatStandsBelowAWordOrAnotherGapIsToldOnce` must fail: the lost row is told twice.

`gap-hides-copy.patch` takes the source mark from the newest entry alone, also where that is a gap that names no message.
`TestTheNextOwnerFindsTheCopyBelowAGap` must fail.

`late-word-hides-copy.patch` does the same where the newest entry is a word that was written late.
`TestTheNextOwnerFindsWhatStandsBelowALateWord` must fail: the message below the word is copied again.

`mailbox-miss-ends-the-chain.patch` takes an entry that one read does not find for gone.
`TestAWrongAnswerHidesNoEntryOfAMailbox` must fail: the message of the copy below a late word is copied again.

`gap-number-without-its-time.patch` takes a gap's number into the row without a time.
`TestALateWordLeavesTheRowAtTheHigherNumber` must fail: the row's form refuses it.

`gap-number-covers-later.patch` takes each message at or below a gap's number for covered.
`TestAGapsNumberCoversNoMessageThatTheLogStoredAfterIt` must fail: none of the new messages at those numbers is copied.

`gap-time-from-newest-entry.patch` compares a message with the stored time of the newest entry.
`TestAGapsNumberCoversNoMessageThatTheLogStoredAfterIt` must fail: the message before the later gap is left out.

`found-gap-over-later-copy.patch` lets a gap that is found late raise the row above a copy of a message that the log stored after that gap.
`TestACopyStoredAfterAGapKeepsTheRowWhenTheGapIsFoundLater` must fail.

`row-number-from-old-log.patch` keeps the log number of a row that comes under the present log.
`TestARowOfTheLogBeforeHidesNoneOfTheNewMessagesAtItsNumbers` must fail: the new messages up to that number are not copied.

`move-note-from-old-log.patch` keeps that row's note of a move's start.
`TestARowOfTheLogBeforeHidesNoneOfTheNewMessagesAtItsNumbers` must fail: the messages before the list that was written back are not copied.

`quiet-row-left.patch` stores no row on the start's own account.
`TestEachStartStoresTheRowsThatItsLoadingChanged` must fail: the row stays under the log before.

`old-row-swept.patch` stores such a row whatever the age of its list entry.
`TestEachStartStoresTheRowsThatItsLoadingChanged` must fail: the session that ended long ago is read and told of a lost row.

`swept-rows-in-mail-line.patch` reads for such a row in the quiet sessions' line.
`TestMailOfAQuietSessionWaitsForNoRowThatAStartStores` must fail.

`named-entry-not-loaded.patch` leaves out the list entry that a row names and only the log holds.
`TestARowsListThatNobodyHoldsStopsTheTakeover` must fail: mail on that list's topic is not copied.

`late-word-lowers-number.patch` gives the row the number of a word that was written late.
`TestALateWordLeavesTheRowAtTheHigherNumber` must fail.

`earlier-log-in-row.patch` puts the log identity of a copy that was made under an earlier one into the row.
`TestACopyUnderAnEarlierLogServesItsMessageUnderThePresentOne` must fail.

`untaken-known-forgotten-at-a-copy.patch` does not call `Known` again where the writer did not take it before a copy.
`untaken-known-forgotten-after-a-failure.patch` does the same after a copy that failed.
`untaken-recover-forgotten.patch` does the same with `Recover`.
`TestANumberThatTheWriterDidNotTakeIsToldAgain` must fail, each in its own row.

`held-back-as-served.patch` counts a message that the copy writer held back as served.
`TestAMessageMissingBelowALateCopyHoldsItsSessionAndThePlace` must fail: the place passes a message that has no copy.

`refusal-takes-list.patch` takes the list too from a former owner's later row.
`TestARefusedRowTakesTheLaterCopyAndKeepsItsOwnList` must fail.

`no-chain-compare.patch` compares no entry with the one before it while its slice runs on.
`TestOneOwnerTellsABrokenChainBeforeTheNewListsCopies` must fail.

`gap-on-written-back.patch` takes the same entry written back for a new one.
`TestOneOwnerTellsABrokenChainBeforeTheNewListsCopies` must fail.

`running-owner-no-chain-compare.patch` leaves the comparison out for a list that this owner has seen come in.
`TestOneOwnerTellsABrokenChainBeforeTheNewListsCopies` must fail.

`written-back-keeps-old-number.patch` keeps the first-writing number of the row for an entry that was written back.
`TestAListWrittenBackCountsFromItsNewNumber` must fail.

`chain-order-by-own-number.patch` orders a replacement chain by the entries' own numbers.
`TestAReplacementOlderByItsFirstWritingLeadsOn` must fail.

`no-takeover-list-sign.patch` goes on without a list that a row names and neither the records nor the log hold.
`TestARowsListThatNobodyHoldsStopsTheTakeover` must fail.

`place-before-list-row.patch` lets the place pass a list before the row names it.
`TestThePlaceWaitsForTheRowThatNamesAList` must fail.

`place-before-gap.patch` lets the place pass a list before its gap is stored.
`TestThePlaceWaitsForTheGapOfABrokenChain` must fail.

`reconstruction-drops-own-cause-gap.patch` tells no missing list and no early subagent mail once the place was lost.
`TestALostPlaceStillTellsWhatALostListAndEarlySubagentMailMean` must fail.

`start-from-record.patch` starts a move again at each later list of the same stay.
`TestATakenMoveDoesNotStartAgain` must fail.

`newest-copy-decides.patch` takes a move as started only once a copy of its stay exists.
`TestATakenMoveDoesNotStartAgain` must fail.

`earlier-stay-copied-again.patch` takes a row for no proof of what an earlier stay owed.
`TestTheNextOwnerCopiesNoMailOfAnEarlierStayAgain` must fail.

`row-without-move-note.patch` does not note the start of a move in the row.
`TestAMoveStartsAtItsRecordedNumberUnderEachIdentity` must fail.

`recovery-bound-without-identity.patch` counts a number of an unknown identity as if it were one of the identity before.
`TestAMoveStartsAtItsRecordedNumberUnderEachIdentity/an unknown stream` must fail.

`compare-whole-text.patch` takes the whole text of an identity for its stream part.
`TestAMoveStartsAtItsRecordedNumberUnderEachIdentity/this log` must fail.

`move-start-by-own-number.patch` starts a move at the list's own number.
`TestAMoveStartsAtItsRecordedNumberUnderEachIdentity/this log` must fail.

`note-first.patch` notes a move's start in the row before the mark is stored.
`TestAStopWithinAMovesStartLosesNothingAndAppliesNoLaterFollow` must fail.

`takeover-by-newest-list.patch` routes a mark's owed mail by the newest list.
`TestAStopWithinAMovesStartLosesNothingAndAppliesNoLaterFollow` must fail.

`sign-across-identities.patch` looks for a list of an earlier log under the present one.
`TestARowsListOfAnEarlierLogIsNoSign` must fail.

`copies-before-compare.patch` copies a new session's waiting mail before it has compared the counts.
`TestWaitingMailThatEndsBeforeItsTurnIsToldBeforeTheFirstCopy` must fail.

`count-only-in-memory.patch` leaves the counts out of the stored mark.
`TestWaitingMailThatEndsBeforeItsTurnIsToldBeforeTheFirstCopy/takeover true` must fail.

`new-session-by-own-number.patch` starts a new session at its first list.
`TestAFirstListCountsFromTheFirstDirectMailThatWaited` must fail.

`subagent-only-from-list.patch` gives a subagent's mail only to a parent whose list names the subject.
`TestASubagentsMailGoesToTheEndOfItsParentsChain` must fail.

`no-subagent-note.patch` forgets a subagent's message from before its parent's first list.
`TestSubagentMailBeforeTheParentsListIsToldAndHidesNoDirectMail` must fail.

`subagent-gap-has-number.patch` gives the row of that gap the number of the subagent's message.
`TestSubagentMailBeforeTheParentsListIsToldAndHidesNoDirectMail` must fail.

`handover-tells-nobody.patch` tells nobody of a changed list or chain.
`TestOwedMailOfAReplacedSessionFollowsTheChainOfItsOwnNumber` must fail.

`route-by-present-chain.patch` routes owed mail by the chain as it is now.
`TestOwedMailOfAReplacedSessionFollowsTheChainOfItsOwnNumber` must fail.

`instruction-by-chain.patch` sends a daemon's instruction to the end of the chain.
`TestAnInstructionStaysWithTheReplacedSessionItNames` must fail.

`own-end-stops-direct-mail.patch` drops direct mail of a session that ended by itself.
`TestEndsLeadDirectMailWhereTheyShould` must fail.

`move-end-as-own-end.patch` treats an end by a move back as the session's own end.
`TestEndsLeadDirectMailWhereTheyShould` must fail.

`chain-ends-at-moved-back.patch` ends a chain at a session that moved back.
`TestEndsLeadDirectMailWhereTheyShould` must fail.

`unfinished-by-slice-place.patch` answers by the slice's place alone, without the session's mark.
`TestAReplacedSessionIsUnfinishedUntilItsMailIsStoredAndHandled` must fail.

`sign-in-is-no-place.patch` asks only for the handover's number, not for the last sign-in's.
`TestAReplacedSessionIsUnfinishedUntilItsMailIsStoredAndHandled` must fail.

`name-without-a-handover-counts.patch` counts the mail of a session that has a list again.
`TestAReplacedSessionIsUnfinishedUntilItsMailIsStoredAndHandled` must fail.

`mark-before-place.patch` reads the mark before the place.
`TestAMarkThatComesBetweenTheTwoReadsLeavesTheSessionUnfinished` must fail.

`no-project-removed.patch` writes no word for a project that a newer list takes away.
`TestARemovedProjectIsToldOnceBeforeLaterCopies` must fail.

`removal-number-before-word.patch` puts the removing list's number into the row before the mailbox holds the word.
`TestAStopBeforeTheWordOfARemovedProjectLeavesItOwed` must fail: a row that tells of a word outlives the word.

`mailbox-name-from-newest.patch` sends a copy to the mailbox name of the newest list, and `list-seq-from-newest.patch` names that list in it.
`TestACopyThatWaitsKeepsTheListThatJudgedIt` must fail for each: the copy waited while a list with fewer projects came.

`wait-for-list.patch` holds the whole slice at a message that waits for the list of private projects.
`slack-passes-without-list.patch` lets an event of Slack pass while that list can't be read, and `unreadable-as-public.patch` takes an unread list for an empty one.
`TestOnlyMailThatNeedsTheListOfPrivateProjectsWaitsForIt` must fail for each: only public mail is copied before the list can be read.

`look-newest-only.patch` compares only the newest number read, also under another lead.
`young-lead-as-good-look.patch` takes a look in a lead's first minute for a good one.
`reads-before-the-lead.patch` takes the numbers of a look before the leader has told its age.
`next-look-from-own-reads.patch` forgets what the takeover compared, and `own-read-below-skipped.patch` compares nothing below the highest of those numbers.
`pass-read-uncompared.patch` leaves out what the old-log pass has read.
`TestTheNextLookFindsEachNumberThatAnotherMessageTook` must fail for each, in the case of its name in `BUILD.bazel`: the place passes a number that another message took.

`late-copy-uncompared.patch` stores the row of a late copy without a look at the log, and `late-copy-not-read.patch` forgets its number once it was right.
`stopped-slice-skips-late-copy.patch` compares no late copy while a note stands.
The same test must fail for each.

`waiting-owner-skips-late-copy.patch` lets an owner that waits at a note read no copies.
`TestANewOwnerThatWaitsAtANoteComparesTheCopiesThatLand` must fail.

`compare-as-place-moves.patch` leaves the comparison of a takeover to the looks of the running slice.
`look-without-later-copies.patch` leaves out the copies above the mailbox place, `below-place-skipped.patch` those of them that name a message at or below the log place, `gap-above-place-uncompared.patch` the gaps, and `mark-uncompared.patch` the marks.
`late-copies-in-one-stretch.patch` reads the log from the oldest number that a copy names up to the place.
`TestANewOwnerComparesEachNumberThatItsStoresName` must fail for each, in the case of its name in `BUILD.bazel`.

`unread-copy-passed.patch` takes a read without an answer for a missing copy, and `only-absent-counts.patch` tries a copy without end that the leader lists and does not give out.
`TestANewOwnerWaitsForACopyOnlyWhileItsReadHasNoAnswer` must fail for each.

`covered-message-without-read.patch` passes a message that the row covers before it reads the session's newest copy.
`TestAMessageThatOnlyTheRowCoversIsNotPassed` must fail: the mailboxes have lost that copy.

`limit-only-at-first-place.patch` compares the last proved number only before the first place after a recovery, and `place-time-anew.patch` only after it.
`place-above-limit-skipped.patch` compares the message at the stored place instead, and `limit-not-read.patch` forgets the number once it was right.
`TestANewOwnerLooksAtTheLastNumberThatTheLossValueProved` must fail for each, in the case of its name in `BUILD.bazel`.

`draw-without-starts.patch` draws a loss value by the notes and the recovery's time alone.
`TestARecoveryDrawsBothValuesAndMakesLostCopiesAgain` must fail.
`recovery-gap-by-newest.patch` leaves the slice that is furthest back out of the value's time.
`TestARecoveryWithNothingLeftCountsItsTimeFromThePlaces` must fail.

`keep-value-of-lost-message.patch` keeps the value that the copies name although the log has lost the message of the places.
`copy-value-over-newer-key.patch` lets the newest copy's value replace a key that names it as the value before.
`TestALostLogKeyGoesByTheMessageThatThePlacesName` must fail for each.

`hole-not-read-again.patch` never asks the leader for the missing number again.
`TestANumberThatTheLeaderMissesForAWhileEndsNoReading` must fail.

`first-start-by-other-places.patch` counts another slice's place as a sign that this one had one, and `first-start-by-note-row.patch` a row that only notes a subagent's mail.
`TestEverySliceBeginsAlikeAtAFirstStart` must fail for each.

`start-line-at-first-start-only.patch` and `end-line-at-first-start-only.patch` each log one of an owner's two lines only where the slice had no place.
`TestEachOwnerLogsWhereItBeginsAndWhenItHasReadToTheEnd` must fail for each.

`rewrite-without-look.patch` writes a place with nothing new to read although the last good look is more than half an hour old.
`TestAPlaceWaitsForALookWithinHalfAnHour/by_the_wall_clock` must fail.

`new-mail-spares-look.patch` does so for a place that new mail moved.
`TestAPlaceWaitsForALookWithinHalfAnHour/by_the_wall_clock` must fail.

`stopped-without-look.patch` does so for the place that says why the slice stands still.
`TestAPlaceWaitsForALookWithinHalfAnHour/by_the_wall_clock` must fail.

`overdue-reading-writes-place.patch` writes the place although the eight places' times were last read more than an hour ago.
`TestWhenTheOwnerMayWriteThePlace/the-eight-times-read-an-hour-ago` must fail.

`place-before-good-look.patch` writes the place over mail of more than half an hour without a good look.
`TestWhenTheOwnerMayWriteThePlace/old-mail-above-the-start` must fail.

`place-by-young-lead.patch` takes a look in a lead's first minute for a good one.
`TestNoPlaceIsWrittenOverOldMailInALeadsFirstMinute` must fail.

`look-of-earlier-lead-counts.patch` lets a good look under an earlier lead count under the present one.
`TestNoPlaceIsWrittenOverOldMailInALeadsFirstMinute` must fail.

`young-place-over-old-mail.patch` takes mail for old only after 71 hours.
`TestNoPlaceIsWrittenOverOldMailInALeadsFirstMinute` must fail.

`place-before-owed-gaps.patch` writes the place while a session still waits for its gap.
`TestNoPlaceIsWrittenBeforeEachSessionIsTold` must fail.

`emptied-log-place-at-once.patch` writes the place over ended mail without a good look where the next message is young.
`TestNoPlaceNamesTheFirstMessageOfAnEmptiedLogBeforeAGoodLook` must fail.

`lost-place-silent.patch` tells a session of a lost place only where its list stands below the first number that is read.
`TestALostPlaceIsToldAndWaitsForAGoodLook` must fail.

`sign-ends-without-the-times.patch` goes on after a sign by the times that it read before the sign.
`TestASliceThatGoesOnAfterASignReadsTheEightTimesAgain` must fail.

`lost-place-written-at-once.patch` writes the first place after a lost one without a good look.
`TestALostPlaceIsToldAndWaitsForAGoodLook` must fail.

`gap-forgotten.patch` lets no gap of a former owner spare a session.
`TestWhatSparesASessionItsGap` must fail.

`stood-still-by-old-gap.patch` lets a gap of 40 hours and more spare a session by its number.
`TestWhatSparesASessionItsGap` must fail.

`copy-number-hides-age.patch` leaves the gap out where the session's newest copy has a later number.
`TestTheStartOfAnOwnerTellsMissingListsAndMailThatEnded` must fail.

`own-place-only.patch` asks for the age of the slice's own place alone.
`TestAPlaceThatNobodyWroteForADayTellsEachSession` must fail.

`still-slice-by-ended-mail.patch` asks for a gap for an old place only where mail ended unread.
`TestAPlaceThatNobodyWroteForADayTellsEachSession` must fail.

`since-of-one-cause.patch` keeps the start of the first cause where two ask for a gap.
`TestEndedMailIsToldFromTheStartOfTheLook/beside_an_old_place` must fail.

`later-gap-ends-debt.patch` lets any answered gap end the debt in a mark.
`TestAnAnsweredGapThatBeginsTooLateLeavesTheEarlierOneOwed` must fail.

`refused-gap-forgotten.patch` keeps no debt in the mark after a refused gap.
`TestARefusedGapStaysOwedUntilItIsAnswered` must fail.

`young-gap-spares-mark.patch` lets a gap from before the mark's last write end the mark's debt.
`TestARefusedGapStaysOwedUntilItIsAnswered` must fail.

`rewrite-drops-owed-gap.patch` drops the debt of a mark from before a recovery.
`TestARefusedGapStaysOwedUntilItIsAnswered` must fail.

`age-by-log-place.patch` looks for ended mail from the log place on and not from the start of the look.
`TestEndedMailIsToldFromTheStartOfTheLook/between_the_start_and_the_place` must fail.

`ended-sum-tells-nobody.patch` tells nobody of mail that ended between the start and the log place.
`TestEndedMailIsToldFromTheStartOfTheLook/between_the_start_and_the_place` must fail.

`ended-sum-never-done.patch` waits for the stored sum over messages that have ended.
`TestThePlaceKeepsItsStartUntilItsSumIsConfirmed` must fail.

`own-message-ends-comparison.patch` leaves the sum out once the start's own message has ended.
`TestTheSumIsComparedOnceTheStartsOwnMessageEnded` must fail.

`takeover-checks-start-only.patch` leaves the stored log place out at a takeover.
`TestATakeoverChecksTheStartThePlaceAndTheStretchBetween/place` must fail.

`takeover-ignores-sum.patch` leaves the stored sum out.
`TestATakeoverChecksTheStartThePlaceAndTheStretchBetween/stretch` must fail.

`takeover-from-log-place.patch` starts the look of a takeover at the log place.
`TestATakeoverChecksTheStartThePlaceAndTheStretchBetween/start` must fail.

`look-leaves-start-out.patch` compares only the numbers above the start.
`TestATakeoverChecksTheStartThePlaceAndTheStretchBetween/start` must fail.

`start-from-own-place.patch` stores the log place as the start.
`TestTheStartFollowsTheLogPlaceOnlyAfterAGoodLook` must fail.

`start-under-young-lead.patch` raises the start after a look in a lead's first minute.
`TestTheStartFollowsTheLogPlaceOnlyAfterAGoodLook` must fail.

`mailbox-place-ahead.patch` lets the mailbox place pass copies of messages above the start.
`TestTheStartFollowsTheLogPlaceOnlyAfterAGoodLook` must fail.

`start-past-owed.patch` raises the start past a message that a session is still owed.
`TestTheStartGoesOnPastASessionsMarkAndNotPastAnOpenCopy` must fail.

`start-waits-for-marks.patch` holds the start until no session is behind.
`TestTheStartGoesOnPastASessionsMarkAndNotPastAnOpenCopy` must fail.

`mark-beyond-start.patch` leaves a mark above the start where it is at a takeover.
`TestAMarkAboveTheStartGoesBackToIt` must fail.

`mark-waits-for-pass.patch` lets the place go on before such a mark is stored again.
`TestAMarkAboveTheStartGoesBackToIt` must fail.

`gap-silent.patch` passes a message that the mailbox hides without a gap.
`TestADueMessageWithoutACopyIsToldOnceInItsPlace` must fail.

`gap-without-older-copy.patch` ends the way down a mailbox by the number that an entry names before it, so a lost place hides what was served.
`TestALostPlaceBringsNoGapForServedMail` must fail.

`unanswered-gap-forgotten.patch` does not judge a message again whose gap was refused.
`TestARefusedGapForAMissingCopyIsJudgedAgain` must fail.

`no-copy-silent.patch` passes a message of which no copy can be made without a gap.
`TestAMessageOfWhichNoCopyCanBeMadeIsToldOnce` must fail.

`no-copy-told-twice.patch` does not find the gap that a former owner wrote for such a message.
`TestAMessageOfWhichNoCopyCanBeMadeIsToldOnce` must fail.

`no-copy-forged-told.patch` gives a gap for a forged message.
`TestAMessageOfWhichNoCopyCanBeMadeIsToldOnce` must fail.

`withheld-told.patch` gives a gap for a message that the session may not see.
`TestAMessageOfWhichNoCopyCanBeMadeIsToldOnce` must fail.

`earlier-copy-by-number-alone.patch` takes a copy under an earlier log for the message's own by its number alone.
`TestWhatAMailboxProvesOfACopy/another-time-under-an-earlier-log` must fail.

`earlier-copy-never-counts.patch` takes no copy under an earlier log for the message's own.
`TestWhatAMailboxProvesOfACopy/the-message-under-an-earlier-log` must fail.

`earlier-copy-time-as-sign.patch` takes another stored time in a copy under an earlier log for a contradiction.
`TestWhatAMailboxProvesOfACopy/another-time-under-an-earlier-log` must fail.

`no-key-count.patch` begins with a reading of the rows and marks that misses a key.
`TestANewOwnerBeginsOnlyWithEveryRowAndMark/a_mark` must fail.

`takeover-writes-unchecked.patch` takes the slice although nobody answered for the message at its start.
`TestATakeoverWaitsForAnAnswerAboutItsStart` must fail.

`pass-takes-short-cut.patch` lets an entry below the mailbox place count as service for a session that is behind.
`TestAPassThatStoppedBeforeItsMarkTellsNoGapTwice` must fail.

`pass-by-row-number.patch` skips, in a new owner's first pass, what the row's number seems to cover.
`TestAPassThatStoppedBeforeItsMarkTellsNoGapTwice` must fail.

`later-pass-by-row-number.patch` does so in the later passes.
`TestARefusedGapForAMissingCopyIsJudgedAgain` must fail.

`start-time-from-log.patch` takes the time of the start after a recovery from the log and not from the loss value.
`TestTheLowerResumePointOfTheTwoKeysWins` must fail.

`missing-row-by-start.patch` looks for lost rows only up to the start of the look.
`TestAMissingRowOfAListAboveTheStartIsTold` must fail.

`loss-key-by-starts.patch` takes the number of a lost loss value from the starts of the looks.
`TestALostLogKeyGoesByTheMessageThatThePlacesName/the_same_message` must fail.

`move-mark-before-gap.patch` stores the mark of a moved session before its gap is answered.
`TestAMoveMissesOnlyMailThatEndedAfterItsStart` must fail.

`stopped-over-sign.patch` writes why the slice stands still into a place whose own message shows a sign.
`TestATakeoverWaitsWhileTheStoresCannotBeTrusted` must fail.

`sessions-above-place-silent.patch` gives the gap for an old place only to sessions whose list stands below the place.
`TestAPlaceThatNobodyWroteForADayTellsEachSession` must fail.

`reset-trusts-first-delivery.patch` lets the first delivery say where a reading begins.
`TestTheReadingGoesOnFromItsPlaceWhereverTheReaderBegins` must fail.

`short-count-taken.patch` takes the count of a server that has just started.
`TestANewOwnerBeginsOnlyWithEveryRowAndMark/a_mark_and_a_server_that_has_just_started` must fail.
