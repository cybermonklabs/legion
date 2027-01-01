// -*- mode: Bluespec; -*-
module way_a_moves_2_test {
  import wayAMoves.* from "./way_a_moves"
  import wayAMovesRuns.* from "./way_a_moves_runs"

  run lateAfterMoveCaseTest = lateAfterMove.expect(VAllShown and VOrder and v.shown == [2, 3, 4, 5])
  run endBehindCaseTest =
    endBehind.expect(VAllShown and VOrder and not(copyPastEnd) and v.mbox.length() == 3 and v.shown == [2, 3, 4, 6])
  run quickBackCaseTest = quickBack.expect(VAllShown and VOrder and v.shown == [2, 3, 4, 5, 6])
  run bucketPreFollowCaseTest =
    bucketPreFollow.expect(movedChecks and hasCopy(2) and not(ent(inForce(2)).tps.contains("B")) and
      v.told.exists(g => g.why == "bucket" and g.lo == 0 and g.hi == 2))
  // Fault "note-first": the first step was the note. The next owner takes the start place as taken, finds no mark,
  // and goes on from the list: 1 to 4 are never copied, and nobody is told.
  run noteFirstTest = stopFirstStep.expect(MovedStandingCopied)
  run stopAfterCopyCaseTest = stopAfterCopy.expect(movedChecks and allCopied(Set(1, 2, 3, 4)) and v.mbox.length() == 4)
  // Fault "no-line-two": the record names the move, so the session counts as away long: no `from`, a gap, and 1 to 4,
  // which the log holds, are never copied.
  run noLineTwoTest = recordStop.expect(MovedStandingCopied)
  run gapStopCaseTest = gapStop.expect(movedChecks and hasCopy(2) and ent(3).from == 0 and toldFor(1))
  run restoreFirstCaseTest =
    restoreFirst.expect(movedChecks and allCopied(Set(1, 2, 3)) and ent(4).from == 0 and ent(4).flid == 1 and v.lid == 2)
  // Fault "word-any-identity": the word counts, the session counts as away long, and 1 to 3 are never copied.
  run wordAnyIdentityTest = restoreFirst.expect(MovedStandingCopied)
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
  // Fault "old-log-copy-counts": copy 2 of the earlier identity counts, and fan-out passes message 1 with no copy.
  run oldLogCopyCountsTest = restoredMoreTopics.then(vbackStep).expect(MovedStandingCopied)
  run followLaterCaseTest = followLater.expect(movedChecks and not(hasCopy(1)) and not(hasCopy(3)) and hasCopy(5))
  // Fault "takeover-by-newest-list": the mark takes list 4 at once, and 2, from before the follow, is copied.
  run takeoverByNewestListTest = followAged.expect(NoEarlyFollowMail)
}
