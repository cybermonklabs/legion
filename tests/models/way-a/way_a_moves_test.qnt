// -*- mode: Bluespec; -*-
module way_a_moves_test {
  import wayAMoves.* from "./way_a_moves"

  // Each step that cannot happen is left out, so that a fault's run ends where the form's run goes on.
  action vfollowOr: bool = if (v.own.on and v.own.todo != []) vfollowStep else all { v' = v }
  action vbackOr: bool =
    if (v.own.on and v.own.todo == [] and v.fan.behind and v.fan.pos < v.slice) vbackStep else all { v' = v }
  action vreadOr: bool =
    if (v.newConn and v.present and v.rec.cw == v.mv and v.rec.place < v.mbox.length()) vread else all { v' = v }
  action vsliceOr: bool = if (v.own.on and v.own.todo == [] and v.slice < v.last) vsliceStep else all { v' = v }
  // After the slice meets a list: the steps of its start place, and the read-back up to the slice's place.
  action vcatchUp: bool =
    vfollowOr.then(vfollowOr).then(vbackOr).then(vbackOr).then(vbackOr).then(vbackOr).then(vbackOr).then(vbackOr)
  // Fan-out handles the whole log (up to eight entries).
  action vfan: bool = vsliceOr.then(vcatchUp)
  action vfanAll: bool = vfan.then(vfan).then(vfan).then(vfan).then(vfan).then(vfan).then(vfan).then(vfan)
  def hasCopy(q: int): bool = v.mbox.indices().exists(i => v.mbox[i].m == q and v.mbox[i].cw == v.mv)

  // M1: on the new path, back to the listener while one copy is unfinished, and onto the new path again. Messages 1, 2
  // on the old path; the move's list at 3; 4, 5 copied and finished; 6 copied, unfinished; the end at 7; 8 on the old
  // path; the second move's list at 9; 10 on the new path.
  action thereBackAgain: bool =
    vinit.then(vpublish).then(vpublish).then(vdeliverOld).then(vdeliverOld)
      .then(vtoNew).then(vpublish).then(vpublish)
      .then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vcatchUp).then(vsliceStep).then(vsliceStep)
      .then(vread).then(vread)
      .then(vpublish).then(vsliceStep)
      .then(vback).then(vdrainOld).then(vpublish).then(vdrainOld)
      .then(vtoNew).then(vpublish)
      .then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vcatchUp).then(vsliceStep).then(vread)
  run thereBackAgainCaseTest = thereBackAgain.expect(VAllShown and VOrder and v.shown == [1, 2, 4, 5, 6, 8, 10])
  // Fault "copies-past-end" breaks VAllShown in the same steps.
  run thereBackAgainCopiesPastEndTest =
    thereBackAgain.expect(VAllShown)
  // Fault "fanout-place" (M1): the old side begins after fan-out's place, past copy 6, which the session had not
  // finished.
  run fanoutPlaceTest = thereBackAgain.expect(VAllShown)

  // M5: the tool's reads, with a copy that fan-out makes after the second read. The form reads F, N, R: the copy of 3
  // is unfinished in no read, so the old side begins after F and delivers 3. Fault "record-first" reads R, N, F: F
  // already covers the copy of 3, nothing counts as unfinished, and the old side begins after 3.
  action readOrder: bool =
    vinit.then(vtoNew).then(vpublish).then(vsliceStep).then(vcatchUp).then(vsliceStep).then(vread)
      .then(vbackPath).then(vtoolRead).then(vtoolRead).then(vpublish).then(vsliceStep).then(vtoolRead)
      .then(vend).then(vnewEnd).then(vserves).then(vdrainOld)
  run readOrderCaseTest = readOrder.expect(VAllShown and VOrder)
  run recordFirstTest = readOrder.expect(VAllShown)

  // M3: on the first stay a former owner copies 2, 3 and 4 by the list at 1 without writing the slice's place, and
  // keeps its copy of 5 in flight; the session finishes 2. Back: the old side begins at 3 and delivers it. The second
  // move starts at 3, with its list at 7; the late copy of 5 lands right after the session's place. The form: it does
  // not count, fan-out copies 4 and 5 anew from the start place, and the read service passes over the late copy.
  action lateAfterMove: bool =
    vinit.then(vtoNew).then(vsliceStep).then(vcatchUp).then(vpublish).then(vpublish).then(vpublish).then(vpublish)
      .then(vownerCopies(2)).then(vownerCopies(3)).then(vownerCopies(4)).then(vlateMake(5)).then(vread)
      .then(vback).then(vdeliverOld)
      .then(vtoNew).then(vlateLand)
      .then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep)
      .then(vcatchUp)
      .then(vreadOr).then(vreadOr).then(vreadOr).then(vreadOr)
  run lateAfterMoveCaseTest = lateAfterMove.expect(VAllShown and VOrder and v.shown == [2, 3, 4, 5])
  // Fault "came-with-ignored": the late copy counts, fan-out takes 4 and 5 as there already, and 4 is never shown.
  run cameWithIgnoredTest = lateAfterMove.expect(VAllShown)
  // Fault "library-takes-late": fan-out keeps the rule, but the library hands the late copy of 5 to the host before 4.
  run libraryTakesLateTest = lateAfterMove.expect(VOrder)
  // Fault RS3 "row-present-change": the row takes the session's present change from the late copy of 5; fan-out skips 4
  // and 5, and 4 is never shown.
  run rowPresentChangeTest = lateAfterMove.expect(VAllShown)
  // The same late copy when the session is not behind after its move (nothing owed before its list): the old side
  // delivered 2 to 5 before the second move, which starts at 6; the late copy of 5 lands, and 8 comes later.
  action lateNotBehind: bool =
    vinit.then(vtoNew).then(vsliceStep).then(vcatchUp).then(vpublish).then(vpublish).then(vpublish).then(vpublish)
      .then(vownerCopies(2)).then(vownerCopies(3)).then(vownerCopies(4)).then(vlateMake(5)).then(vread)
      .then(vback).then(vdrainOld)
      .then(vtoNew).then(vlateLand).then(vpublish)
      .then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep)
      .then(vcatchUp).then(vsliceStep).then(vread).then(vread)
  run lateNotBehindCaseTest = lateNotBehind.expect(VAllShown and VOrder and not(v.fan.behind))

  // T1: the session is suspended on the new path (its mark at 2) while 3 and 4 come; it moves back with them owed.
  // The old side begins at the mark.
  action backOwed: bool =
    vinit.then(vtoNew).then(vsliceStep).then(vcatchUp).then(vpublish).then(vsliceStep).then(vread).then(vsuspend)
      .then(vpublish).then(vpublish).then(vsliceStep).then(vsliceStep)
      .then(vback).then(vdrainOld)
  run backOwedCaseTest = backOwed.expect(VAllShown and VOrder and v.shown == [2, 3, 4])
  // Fault "slice-place" (T1): F is the slice's place, and 3 and 4 are never shown.
  run slicePlaceTest = backOwed.expect(VAllShown)

  // M2: the slice is behind the end's place when the end is written: the tool reads (F = 2), then 3 and 4 come, the
  // end lands at 5, and only then the slice passes 3 to 6; fan-out copies 3 and 4 and stops at the end, so 6 gets no
  // copy. The old side begins after F and delivers 3, 4 and 6 again; the host hides the second 3 and 4.
  action endBehind: bool =
    vinit.then(vtoNew).then(vsliceStep).then(vcatchUp).then(vpublish).then(vsliceStep).then(vread)
      .then(vbackPath).then(vtoolRead).then(vtoolRead).then(vtoolRead).then(vpublish).then(vpublish).then(vend)
      .then(vpublish).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vreadOr).then(vreadOr)
      .then(vnewEnd).then(vserves).then(vdrainOld)
  run endBehindCaseTest =
    endBehind.expect(VAllShown and VOrder and not(copyPastEnd) and v.mbox.length() == 3 and v.shown == [2, 3, 4, 6])

  // M4: the session is suspended (mark at 2) and moves back; its mark ends only when the slice passes the end at 5.
  action markAtBack: bool =
    vinit.then(vtoNew).then(vsliceStep).then(vcatchUp).then(vpublish).then(vsliceStep).then(vread).then(vsuspend)
      .then(vpublish).then(vpublish).then(vback)
  run markAtBackCaseTest =
    markAtBack.expect(v.fan.behind).then(vsliceStep).then(vsliceStep).then(vsliceStep)
      .then(vdrainOld).expect(not(v.fan.behind) and VAllShown and VOrder)

  // A session moves over, back and over again. The first stay: the list at 1, copies of 2 to 5, the session finishes 2.
  // Back: the old side begins at 3 and delivers it. The second stay starts at 3 with its list at 7: fan-out takes the
  // start place, copies 4 and 5 anew, and the session reads them.
  action overBackOver: bool =
    vinit.then(vtoNew).then(vpublish).then(vpublish).then(vpublish).then(vpublish)
      .then(vsliceStep).then(vcatchUp).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vread)
      .then(vback).then(vdeliverOld)
      .then(vtoNew).then(vsliceStep).then(vsliceStep).then(vcatchUp).then(vreadOr).then(vreadOr)
  run overBackOverCaseTest = overBackOver.expect(VAllShown and VOrder and v.shown == [2, 3, 4, 5])
  // Fault RS1 row-of-earlier-stay: fan-out's skip takes the first stay's copies of 4 and 5 as there already, which the
  // read service passes over; 4 and 5 are never shown.
  run rowOfEarlierStayTest = overBackOver.expect(VAllShown)
  // With a session that is behind when it goes back: the first stay copies 2 to 4, the session finishes 2 and is
  // suspended with its mark at 4 while 5 and 6 come. Back: the old side begins at 3 and delivers it. The second move
  // starts at 3 (list at 8) while the first stay's mark (4) still stands.
  action behindBack: bool =
    vinit.then(vtoNew).then(vpublish).then(vpublish).then(vpublish)
      .then(vsliceStep).then(vcatchUp).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vread).then(vsuspend)
      .then(vpublish).then(vpublish).then(vsliceStep).then(vsliceStep)
      .then(vback).then(vdeliverOld).then(vtoNew)
  // The tool on a quick way back reads F as the move's start (3), and the old side delivers 4, 5 and 6.
  action quickBack: bool = behindBack.then(vback).then(vdrainOld)
  run quickBackCaseTest = quickBack.expect(VAllShown and VOrder and v.shown == [2, 3, 4, 5, 6])
  // Fault RS2 mark-of-earlier-stay: F is the old mark (4), and the old side begins at 5; 4 is never shown.
  run quickBackMarkTest = quickBack.expect(VAllShown)
  // A new owner takes the start place of the second move from its list, and its read-back copies 4, 5 and 6.
  action ownerBack: bool =
    behindBack.then(vstop).then(vtakeover).then(vcatchUp).then(vreadOr).then(vreadOr).then(vreadOr)
  run ownerBackCaseTest = ownerBack.expect(VAllShown and VOrder and v.shown == [2, 3, 4, 5, 6])
  // Fault RS2: the new owner keeps the standing mark (4), and 4 is never copied.
  run ownerBackMarkTest = ownerBack.expect(VAllShown)
  // The place passes a list entry before the row names it. The move's list at 1 follows A and B; the host saves the
  // word; B's message 2 is copied; the session ends B (list at 3, A alone). The slice passes 3, the owner stops, and a
  // new owner takes over with no newer list after 3; B's message 4 comes. The form: the row names 3, and 4 gets no
  // copy. Fault "place-before-list-row": the row still names 1, the new owner goes on by it, and 4 is copied though B
  // has ended: MovedNoUnaskedCopy breaks, since list 3, in force at 4, does not follow B.
  action endedBeforeRow: bool =
    vinitWith(Set("A", "B")).then(vtoNew).then(vsave).then(vsliceStep).then(vcatchUp)
      .then(vpublishOn("B")).then(vsliceStep).then(vstate(Set("A"))).then(vrsDecide).then(vrsList)
      .then(vsliceStep).then(vstop).then(vtakeover).then(vpublishOn("B")).then(vsliceStep)
  run endedBeforeRowCaseTest = endedBeforeRow.expect(movedChecks and v.fan.lst.num == 3 and hasCopy(2) and not(hasCopy(4)))
  run placeBeforeListRowTest = endedBeforeRow.expect(MovedNoUnaskedCopy)

  // ---- The start place at a move ----
  // Messages 1 to 4 come on the old path, which delivers none of them; the move starts at 0, and its first list
  // stands at 5. Fan-out's slice meets the list.
  action owed4: bool = vinit.then(vpublish).then(vpublish).then(vpublish).then(vpublish).then(vtoNew)
  action atList: bool = owed4.then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep)
  def allCopied(s: Set[int]): bool = s.forall(q => hasCopy(q))
  // A new owner after a stop.
  action anew: bool = vstop.then(vtakeover).then(vcatchUp)
  // The owner stops after its first step of the start place, between the mark and the note. The next owner finds no
  // note, takes the start place again, and copies 1 to 4.
  action stopFirstStep: bool = atList.then(vfollowStep).then(anew).then(vfanAll)
  run stopMarkNoteCaseTest = stopFirstStep.expect(movedChecks and allCopied(Set(1, 2, 3, 4)))
  // Fault "note-first": the first step was the note. The next owner takes the start place as taken, finds no mark,
  // and goes on from the list: 1 to 4 are never copied, and nobody is told.
  run noteFirstTest = stopFirstStep.expect(MovedStandingCopied)
  // Stopped between the note and the first copy: the next owner finds the note and the mark, and reads back from it.
  action stopNoteCopy: bool = atList.then(vfollowStep).then(vfollowStep).then(anew).then(vfanAll)
  run stopNoteCopyCaseTest = stopNoteCopy.expect(movedChecks and allCopied(Set(1, 2, 3, 4)))
  // Stopped after the first copy.
  action stopAfterCopy: bool =
    atList.then(vfollowStep).then(vfollowStep).then(vbackStep).then(anew).then(vfanAll)
  run stopAfterCopyCaseTest = stopAfterCopy.expect(movedChecks and allCopied(Set(1, 2, 3, 4)) and v.mbox.length() == 4)
  // Then, stopped after the first copy and after two more, fan-out's bucket comes back empty: the next owner finds no
  // row, takes the start place again, passes over what the newest copy (3) covers and copies 4; the session hears of a
  // gap up to the list (the one look).
  action bucketAfterCopies: bool =
    atList.then(vfollowStep).then(vfollowStep).then(vbackStep).then(vstop).then(vtakeover).then(vbackStep)
      .then(vbackStep).then(vbucketLost).then(vtakeover).then(vcatchUp).then(vfanAll)
  run bucketAfterCopiesCaseTest =
    bucketAfterCopies.expect(movedChecks and allCopied(Set(1, 2, 3, 4)) and v.mbox.length() == 4 and
      v.told.exists(g => g.why == "bucket"))
  // Fault "newest-copy-decides": the newest copy names the move, so the next owner takes the start place as taken and
  // goes on from the list: 4 is never copied, though the log holds it (the gap is told).
  run newestCopyDecidesTest = bucketAfterCopies.expect(MovedStandingCopied)

  // The read service stops between its record write and its list write. The library asks again; the record names the
  // move with the word, so the list is still the first and carries `from`.
  action recordStop: bool =
    vinit.then(vpublish).then(vpublish).then(vpublish).then(vpublish).then(vmove)
      .then(vrsDecide).then(vrsStop).then(vrsDecide).then(vrsList).then(vfanAll)
  run recordStopCaseTest = recordStop.expect(movedChecks and allCopied(Set(1, 2, 3, 4)) and ent(5).from == 0)
  // Fault "no-line-two": the record names the move, so the session counts as away long: no `from`, a gap, and 1 to 4,
  // which the log holds, are never copied.
  run noLineTwoTest = recordStop.expect(MovedStandingCopied)

  // A second stop after a noted gap. Message 1 at hour 0, 2 at hour 50, the move at hour 50 from 0; the record write, a
  // stop; at hour 80 message 1 has ended, the retry notes the gap up to 1 (a record write) and stops again; the third
  // try still finds the word, and the list carries `from`: 2 is copied, the gap is told.
  action gapStop: bool =
    vinit.then(vpublish).then(vhours(50)).then(vpublish).then(vmove).then(vrsDecide).then(vrsStop)
      .then(vhours(30)).then(vrsDecide).then(vrsStop).then(vrsDecide).then(vrsList).then(vfanAll)
  run gapStopCaseTest = gapStop.expect(movedChecks and hasCopy(2) and ent(3).from == 0 and toldFor(1))
  // Fault "word-next-write": the noted gap's write took the word out, so the third try counts as away long: 2 is
  // never copied.
  run wordNextWriteTest = gapStop.expect(MovedStandingCopied)

  // An agent that slept through its move signs in after 100 hours. Message 1 at hour 0, the move, 2 at hour 40, 3 at
  // hour 80; at hour 100 the first list: the record, the copies and the word name no move, so it is the first, with
  // `from`; 1 has ended (a gap), 2 and 3 are copied and read.
  action sleeper: bool =
    vinit.then(vpublish).then(vleave).then(vmove).then(vhours(40)).then(vpublish).then(vhours(40)).then(vpublish)
      .then(vhours(20)).then(vreturn).then(vrsDecide).then(vrsList).then(vfanAll).then(vreadOr).then(vreadOr)
  run sleeperCaseTest =
    sleeper.expect(movedChecks and ent(4).from == 0 and allCopied(Set(2, 3)) and toldFor(1) and v.shown == [2, 3])

  // A session moved, following A and B; the host saves the word; the first record write after the list takes the word
  // out; the session ends B (list 2, which keeps `from`) and is away 120 hours. A message of A at hour 60 (3) is
  // copied, one of B (4) is not, and one of A at hour 119 (5) is not: the list ended at hour 72. At its sign-in (list
  // 6) the record names the move without the word: no `from`, the gap is told, and B stays ended.
  action away120: bool =
    vinitWith(Set("A", "B")).then(vtoNew).then(vsave).then(vfanAll).then(vrsClose)
      .then(vstate(Set("A"))).then(vrsDecide).then(vrsList).then(vsave).then(vfanAll).then(vleave)
      .then(vhours(60)).then(vpublishOn("A")).then(vpublishOn("B")).then(vfanAll)
      .then(vhours(59)).then(vpublishOn("A")).then(vfanAll)
      .then(vhours(1)).then(vreturn).then(vrsDecide).then(vrsList).then(vfanAll).then(vreadOr).then(vreadOr)
  run away120CaseTest =
    away120.expect(movedChecks and hasCopy(3) and not(hasCopy(4)) and not(hasCopy(5)) and ent(6).from == -1 and
      ent(6).tps == Set("A") and v.told.exists(g => g.why == "away" and g.lo < 5 and 5 <= g.hi) and v.shown == [3])
  // Fault "old-topics-always": the list at the sign-in adds the old side's topics though the word names the move, and
  // B comes back.
  run oldTopicsAlwaysTest = away120.expect(TopicStaysEnded)

  // Fan-out stands still; the agent's first list stands and its host saves the word; the log and the records come back
  // from a backup after the move and before the list. The word names the old log's identity, so it does not count: the
  // next list is the first again, with `from` under the old identity, and 1 to 3 are copied.
  action restoreFirst: bool =
    vinit.then(vpublish).then(vpublish).then(vpublish).then(vmove).then(vbackup).then(vrsDecide).then(vrsList)
      .then(vsave).then(vrestore).then(vstate(Set("A"))).then(vrsDecide).then(vrsList).then(vfanAll)
  run restoreFirstCaseTest =
    restoreFirst.expect(movedChecks and allCopied(Set(1, 2, 3)) and ent(4).from == 0 and ent(4).flid == 1 and v.lid == 2)
  // Fault "word-any-identity": the word counts, the session counts as away long, and 1 to 3 are never copied.
  run wordAnyIdentityTest = restoreFirst.expect(MovedStandingCopied)

  // The backup is from before the move's start. Message 1, the backup, 2 and 3, which the old side delivers; the move
  // from 3; the log comes back with 1 alone, so a new message takes number 2 and the list 3, with `from` 3 under the
  // old identity. Fan-out begins at the restored end (1), and copies the new message.
  action restoreBeforeMove: bool =
    vinit.then(vpublish).then(vbackup).then(vpublish).then(vpublish).then(vdeliverOld).then(vdeliverOld)
      .then(vdeliverOld).then(vmove).then(vrestore).then(vpublish).then(vrsDecide).then(vrsList).then(vfanAll)
  run restoreBeforeMoveCaseTest = restoreBeforeMove.expect(movedChecks and hasCopy(2) and ent(3).from == 3)
  // Fault "start-from-record": the record of moves came back from before the move and names none, so fan-out takes no
  // start place and the new message is never copied.
  run startFromRecordTest = restoreBeforeMove.expect(MovedStandingCopied)
  // Fault "from-number-raw": fan-out begins at `from`'s number (3) under the new identity, past the new message.
  run fromNumberRawTest = restoreBeforeMove.expect(MovedStandingCopied)

  // The second list of a stay (a renewal) is written while the slice is behind both; the first is replaced on the list
  // subject, so the slice meets the second alone, which keeps `from`: 1 to 3 are copied.
  action renewedBehind: bool =
    vinit.then(vpublish).then(vpublish).then(vpublish).then(vtoNew).then(vstate(Set("A"))).then(vrsDecide)
      .then(vrsList).then(vfanAll)
  run renewedBehindCaseTest = renewedBehind.expect(movedChecks and allCopied(Set(1, 2, 3)) and ent(5).from == 0)
  // Fault "later-list-no-from": the second list has no `from`; fan-out begins at its place, and 1 to 3 are never
  // copied, with nobody told.
  run laterListNoFromTest = renewedBehind.expect(MovedStandingCopied)

  // A quiet agent follows A; a message of B (1) before its move, its first list (2), another of B (3); then it follows
  // B (list 4, which keeps `from`), and a third of B (5) comes. The row's note names the move, so fan-out takes no
  // start place again: only 5 is copied.
  action followLater: bool =
    vinit.then(vpublishOn("B")).then(vtoNew).then(vsave).then(vfanAll).then(vpublishOn("B"))
      .then(vstate(Set("A", "B"))).then(vrsDecide).then(vrsList).then(vsave).then(vfanAll)
      .then(vpublishOn("B")).then(vfanAll)
  run followLaterCaseTest = followLater.expect(movedChecks and not(hasCopy(1)) and not(hasCopy(3)) and hasCopy(5))
  // Fault "row-lacks-note": the second list makes fan-out take the start place again, by the list that names B, and
  // 1 and 3 are copied: mail from before the follow.
  run rowLacksNoteTest = followLater.expect(NoEarlyFollowMail)

  // B's message 1 predates its follow; A's message 2 is owed. Fan-out marks from 0 by first list 3 (A), but has not
  // written its note when list 4 (A, B) lands. The takeover keeps the mark's list below 4, then uses list 4 from 4 on.
  action followBetweenMarkNote: bool =
    vinit.then(vpublishOn("B")).then(vpublish).then(vtoNew).then(vsave)
      .then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vfollowStep)
      .then(vstate(Set("A", "B"))).then(vrsDecide).then(vrsList)
      .then(vstop).then(vtakeover).then(vfollowStep).then(vfollowStep)
      .then(vbackStep).then(vbackStep).then(vbackStep).then(vsliceStep)
  run followBetweenMarkNoteCaseTest =
    followBetweenMarkNote.expect(NoEarlyFollowMail and MovedStandingCopied and MovedNoSilentLoss
      and not(hasCopy(1)) and hasCopy(2))
  run takeoverByNewestListTest = followBetweenMarkNote.expect(NoEarlyFollowMail)
}
