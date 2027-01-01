// -*- mode: Bluespec; -*-
module way_a_moves_1_test {
  import wayAMoves.* from "./way_a_moves"
  import wayAMovesRuns.* from "./way_a_moves_runs"

  run readOrderCaseTest = readOrder.expect(VAllShown and VOrder)
  run backOwedCaseTest = backOwed.expect(VAllShown and VOrder and v.shown == [2, 3, 4])
  run overBackOverCaseTest = overBackOver.expect(VAllShown and VOrder and v.shown == [2, 3, 4, 5])
  run endedBeforeRowCaseTest = endedBeforeRow.expect(movedChecks and v.fan.lst.num == 3 and hasCopy(2) and not(hasCopy(4)))
  run placeBeforeListRowTest = endedBeforeRow.expect(MovedNoUnaskedCopy)
  run stopNoteCopyCaseTest = stopNoteCopy.expect(movedChecks and allCopied(Set(1, 2, 3, 4)))
  // Fault "own-log-copy-ignored": the skip leaves out the copies of the present log identity too, so the next owner
  // copies 1 to 3 again under the same identity.
  run ownLogCopyIgnoredTest = bucketAfterCopies.expect(MovedNoRepeat)
  run recordStopCaseTest = recordStop.expect(movedChecks and allCopied(Set(1, 2, 3, 4)) and ent(5).from == 0)
  run away120CaseTest =
    away120.expect(movedChecks and hasCopy(3) and not(hasCopy(4)) and not(hasCopy(5)) and ent(6).from == -1 and
      ent(6).tps == Set("A") and v.told.exists(g => g.why == "away" and g.lo < 5 and 5 <= g.hi) and v.shown == [3])
  // Fault "old-topics-always": the list at the sign-in adds the old side's topics though the word names the move, and
  // B comes back.
  run oldTopicsAlwaysTest = away120.expect(TopicStaysEnded)
  // Fault "from-number-raw": fan-out begins at `from`'s number (3) under the new identity, past the new message.
  run fromNumberRawTest = restoreBeforeMove.expect(MovedStandingCopied)

  // The note of a list that the restore took away is void: the session moves; a backup; B's message 1; the first list
  // (2, A) with `from` 0, whose start fan-out takes, mark and note. The log comes back empty; the session follows B,
  // and the record makes list 1 (A, B) the first again, with `from` 0 under the old identity. The note is void, so
  // fan-out takes that start, and B's message 2 is copied.
  run restoreVoidsNoteCaseTest = vinit.then(vmove).then(vbackup).then(vpublishOn("B")).then(vrsDecide).then(vrsList)
    .then(vsliceStep).then(vsliceStep).then(vfollowStep).then(vfollowStep).then(vrestore).then(vtakeover)
    .then(vstate(Set("A", "B"))).then(vrsDecide).then(vrsList).then(vsliceStep).then(vfollowStep).then(vfollowStep)
    .then(vpublishOn("B")).then(vsliceStep).then(vbackStep).then(vbackStep)
    .expect(movedChecks and v.mbox.length() == 1 and hasCopy(2))
  // A restore ends the owner's work (k3-between): the owner read the move's start (1) by list 3 and has not written
  // the mark when the log comes back empty. A's message 1 of the new log comes, and the next list (2) is the first
  // again; the new owner begins at the restored end (0), and copies it.
  run restoreEndsOwnerCaseTest = vinit.then(vbackup).then(vstop).then(vtakeover).then(vpublishOn("B"))
    .then(vdeliverOld).then(vsliceStep).then(vmove).then(vleave).then(vpublish).then(vrsDecide).then(vrsList)
    .then(vsliceStep).then(vreturn).then(vsave).then(vsliceStep).then(vrestore).then(vpublish).then(vrsDecide)
    .then(vrsList).then(vtakeover).then(vcatchUp).then(vfanAll)
    .expect(movedChecks and hasCopy(1) and v.lid == 2 and v.own.todo == [])
  // The next list (4) is of line (1): it takes `from` -1 from list 3, and `r3` with it.
  run lineThreeRenewedCaseTest = lineThree.then(vstate(Set("A"))).then(vrsDecide).then(vrsList).then(vfanAll)
    .expect(movedChecks and ent(4).kind == "list" and ent(4).from == -1 and ent(4).r3 and toldFor(2))
  run renewedAgedCaseTest = renewedAged.expect(movedChecks and hasCopy(2) and ent(3).from == 0)
  // Fault "row-lacks-note": the second list makes fan-out take the start place again, by the list that names B, and
  // 1 and 3 are copied: mail from before the follow.
  run rowLacksNoteTest = followLater.expect(NoEarlyFollowMail)
  run followAgedCaseTest = followAged.expect(movedChecks and not(hasCopy(2)) and hasCopy(3))
}
