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
