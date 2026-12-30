// -*- mode: Bluespec; -*-
module way_a_moves_1_test {
  import wayAMoves.* from "./way_a_moves"
  import wayAMovesRuns.* from "./way_a_moves_runs"

  run readOrderCaseTest = readOrder.expect(VAllShown and VOrder)
  run backOwedCaseTest = backOwed.expect(VAllShown and VOrder and v.shown == [2, 3, 4])
  run overBackOverCaseTest = overBackOver.expect(VAllShown and VOrder and v.shown == [2, 3, 4, 5])
  run endedBeforeRowCaseTest = endedBeforeRow.expect(movedChecks and v.fan.lst.num == 3 and hasCopy(2) and not(hasCopy(4)))
  run placeBeforeListRowTest = endedBeforeRow.expect(MovedNoUnaskedCopy)
  run stopAfterCopyCaseTest = stopAfterCopy.expect(movedChecks and allCopied(Set(1, 2, 3, 4)) and v.mbox.length() == 4)
  // Fault "own-log-copy-ignored": the skip leaves out the copies of the present log identity too, so the next owner
  // copies 1 to 3 again under the same identity.
  run ownLogCopyIgnoredTest = bucketAfterCopies.expect(MovedNoRepeat)
  run gapStopCaseTest = gapStop.expect(movedChecks and hasCopy(2) and ent(3).from == 0 and toldFor(1))
  // Fault "old-topics-always": the list at the sign-in adds the old side's topics though the word names the move, and
  // B comes back.
  run oldTopicsAlwaysTest = away120.expect(TopicStaysEnded)
  run restoreFirstCaseTest =
    restoreFirst.expect(movedChecks and allCopied(Set(1, 2, 3)) and ent(4).from == 0 and ent(4).flid == 1 and v.lid == 2)
  // Fault "from-number-raw": fan-out begins at `from`'s number (3) under the new identity, past the new message.
  run fromNumberRawTest = restoreBeforeMove.expect(MovedStandingCopied)
  run restoreVoidsStayCaseTest =
    restoreStay.then(vsliceStep).then(vsliceStep).expect(movedChecks and v.fan.stay == 0 and v.mbox == [])
  // The read service's gap after a restore (k2-between): the record names the move with the word, and the backup is
  // taken; the first list (1) stands, and fan-out takes its start. The log comes back empty; B's message 1 and A's 2
  // and 3 come; at hour 80 the next list (4) is the first again, with `from` 0, and the gap from the restored end up
  // to 4 is told. The note is void, so fan-out begins again at 0 and copies 2 and 3.
  run restoreGapCaseTest = vinit.then(vstop).then(vmove).then(vrsDecide).then(vrsStop).then(vbackup).then(vrsDecide)
    .then(vrsList).then(vtakeover).then(vfollowStep).then(vsave).then(vfollowStep).then(vrestore).then(vtakeover)
    .then(vhours(40)).then(vpublishOn("B")).then(vpublish).then(vpublish).then(vsliceStep).then(vleave).then(vreturn)
    .then(vrsDecide).then(vsliceStep).then(vsliceStep).then(vhours(40)).then(vrsList).then(vfanAll)
    .expect(movedChecks and allCopied(Set(2, 3)) and toldFor(2) and toldFor(3) and not(hasCopy(1)))
  run restoredListWithMoreTopicsCaseTest = restoredMoreTopics.then(vfanAll)
    .expect(movedChecks and MovedNoRepeat and v.lid == 2 and v.mbox.length() == 3 and hasCopy(1)
      and v.mbox.indices().filter(i => v.mbox[i].m == 2).map(i => v.mbox[i].lid) == Set(1, 2))
  run followLaterCaseTest = followLater.expect(movedChecks and not(hasCopy(1)) and not(hasCopy(3)) and hasCopy(5))
  // Fault "row-lacks-note": the second list makes fan-out take the start place again, by the list that names B, and
  // 1 and 3 are copied: mail from before the follow.
  run rowLacksNoteTest = followLater.expect(NoEarlyFollowMail)
}
