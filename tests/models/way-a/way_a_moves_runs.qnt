// -*- mode: Bluespec; -*-
module wayAMovesRuns {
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

  // M5: the tool's reads, with a copy that fan-out makes after the second read. The form reads F, N, R: the copy of 3
  // is unfinished in no read, so the old side begins after F and delivers 3. Fault "record-first" reads R, N, F: F
  // already covers the copy of 3, nothing counts as unfinished, and the old side begins after 3.
  action readOrder: bool =
    vinit.then(vtoNew).then(vpublish).then(vsliceStep).then(vcatchUp).then(vsliceStep).then(vread)
      .then(vbackPath).then(vtoolRead).then(vtoolRead).then(vpublish).then(vsliceStep).then(vtoolRead)
      .then(vend).then(vnewEnd).then(vserves).then(vdrainOld)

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
  // The same late copy when the session is not behind after its move (nothing owed before its list): the old side
  // delivered 2 to 5 before the second move, which starts at 6; the late copy of 5 lands, and 8 comes later.
  action lateNotBehind: bool =
    vinit.then(vtoNew).then(vsliceStep).then(vcatchUp).then(vpublish).then(vpublish).then(vpublish).then(vpublish)
      .then(vownerCopies(2)).then(vownerCopies(3)).then(vownerCopies(4)).then(vlateMake(5)).then(vread)
      .then(vback).then(vdrainOld)
      .then(vtoNew).then(vlateLand).then(vpublish)
      .then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep)
      .then(vcatchUp).then(vsliceStep).then(vread).then(vread)

  // T1: the session falls behind on the new path (its mark at 2) while 3 and 4 come; it moves back with them owed.
  // The old side begins at the mark.
  action backOwed: bool =
    vinit.then(vtoNew).then(vsliceStep).then(vcatchUp).then(vpublish).then(vsliceStep).then(vread).then(vsuspend)
      .then(vpublish).then(vpublish).then(vsliceStep).then(vsliceStep)
      .then(vback).then(vdrainOld)

  // M2: the slice is behind the end's place when the end is written: the tool reads (F = 2), then 3 and 4 come, the
  // end lands at 5, and only then the slice passes 3 to 6; fan-out copies 3 and 4 and stops at the end, so 6 gets no
  // copy. The old side begins after F and delivers 3, 4 and 6 again; the host hides the second 3 and 4.
  action endBehind: bool =
    vinit.then(vtoNew).then(vsliceStep).then(vcatchUp).then(vpublish).then(vsliceStep).then(vread)
      .then(vbackPath).then(vtoolRead).then(vtoolRead).then(vtoolRead).then(vpublish).then(vpublish).then(vend)
      .then(vpublish).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vreadOr).then(vreadOr)
      .then(vnewEnd).then(vserves).then(vdrainOld)

  // M4: the session falls behind (mark at 2) and moves back; its mark ends only when the slice passes the end at 5.
  action markAtBack: bool =
    vinit.then(vtoNew).then(vsliceStep).then(vcatchUp).then(vpublish).then(vsliceStep).then(vread).then(vsuspend)
      .then(vpublish).then(vpublish).then(vback)

  // A session moves over, back and over again. The first stay: the list at 1, copies of 2 to 5, the session finishes 2.
  // Back: the old side begins at 3 and delivers it. The second stay starts at 3 with its list at 7: fan-out takes the
  // start place, copies 4 and 5 anew, and the session reads them.
  action overBackOver: bool =
    vinit.then(vtoNew).then(vpublish).then(vpublish).then(vpublish).then(vpublish)
      .then(vsliceStep).then(vcatchUp).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vread)
      .then(vback).then(vdeliverOld)
      .then(vtoNew).then(vsliceStep).then(vsliceStep).then(vcatchUp).then(vreadOr).then(vreadOr)
  // With a session that is behind when it goes back: the first stay copies 2 to 4, the session finishes 2 and falls
  // behind with its mark at 4 while 5 and 6 come. Back: the old side begins at 3 and delivers it. The second move
  // starts at 3 (list at 8) while the first stay's mark (4) still stands.
  action behindBack: bool =
    vinit.then(vtoNew).then(vpublish).then(vpublish).then(vpublish)
      .then(vsliceStep).then(vcatchUp).then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vread).then(vsuspend)
      .then(vpublish).then(vpublish).then(vsliceStep).then(vsliceStep)
      .then(vback).then(vdeliverOld).then(vtoNew)
  // The tool on a quick way back reads F as the move's start (3), and the old side delivers 4, 5 and 6.
  action quickBack: bool = behindBack.then(vback).then(vdrainOld)
  // A new owner takes the start place of the second move from its list, and its read-back copies 4, 5 and 6.
  action ownerBack: bool =
    behindBack.then(vstop).then(vtakeover).then(vcatchUp).then(vreadOr).then(vreadOr).then(vreadOr)
  // The place passes a list entry before the row names it. The move's list at 1 follows A and B; the host saves the
  // word; B's message 2 is copied; the session ends B (list at 3, A alone). The slice passes 3, the owner stops, and a
  // new owner takes over with no newer list after 3; B's message 4 comes. The form: the row names 3, and 4 gets no
  // copy. Fault "place-before-list-row": the row still names 1, the new owner goes on by it, and 4 is copied though B
  // has ended: MovedNoUnaskedCopy breaks, since list 3, in force at 4, does not follow B.
  action endedBeforeRow: bool =
    vinitWith(Set("A", "B")).then(vtoNew).then(vsave).then(vsliceStep).then(vcatchUp)
      .then(vpublishOn("B")).then(vsliceStep).then(vstate(Set("A"))).then(vrsDecide).then(vrsList)
      .then(vsliceStep).then(vstop).then(vtakeover).then(vpublishOn("B")).then(vsliceStep)

  // A list that the gap of a bucket loss covers: the move's list at 1 follows A, and fan-out takes it. The library
  // states A and B; the agent leaves, 80 hours pass, and fan-out's bucket comes back empty. B's message 2 comes, and
  // the list at 3 (A and B, from 0) replaces the one at 1, which has ended by age. The new owner takes the start place
  // 0 of the list at 3, tells a gap up to 2, and copies 2, which the list at 1, in force at 2, does not follow. The gap
  // covers the copy.
  action bucketPreFollow: bool =
    vinit.then(vtoNew).then(vstate(Set("A", "B"))).then(vrsDecide).then(vsliceStep).then(vfollowStep)
      .then(vfollowStep).then(vbackStep).then(vleave).then(vhours(40)).then(vhours(40)).then(vbucketLost)
      .then(vpublishOn("B")).then(vrsList).then(vtakeover).then(vfollowStep).then(vfollowStep).then(vsliceStep)
      .then(vsliceStep)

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
  // Stopped between the note and the first copy: the next owner finds the note and the mark, and reads back from it.
  action stopNoteCopy: bool = atList.then(vfollowStep).then(vfollowStep).then(anew).then(vfanAll)
  // Stopped after the first copy.
  action stopAfterCopy: bool =
    atList.then(vfollowStep).then(vfollowStep).then(vbackStep).then(anew).then(vfanAll)
  // Then, stopped after the first copy and after two more, fan-out's bucket comes back empty: the next owner finds no
  // row, takes the start place again, passes over what the newest copy (3) covers and copies 4; the session hears of a
  // gap up to the list (the one look).
  action bucketAfterCopies: bool =
    atList.then(vfollowStep).then(vfollowStep).then(vbackStep).then(vstop).then(vtakeover).then(vbackStep)
      .then(vbackStep).then(vbucketLost).then(vtakeover).then(vcatchUp).then(vfanAll)

  // The read service stops between its record write and its list write. The library asks again; the record names the
  // move with the word, so the list is still the first and carries `from`.
  action recordStop: bool =
    vinit.then(vpublish).then(vpublish).then(vpublish).then(vpublish).then(vmove)
      .then(vrsDecide).then(vrsStop).then(vrsDecide).then(vrsList).then(vfanAll)

  // A second stop after a noted gap. Message 1 at hour 0, 2 at hour 50, the move at hour 50 from 0; the record write, a
  // stop; at hour 80 message 1 has ended, the retry notes the gap up to 1 (a record write) and stops again; the third
  // try still finds the word, and the list carries `from`: 2 is copied, the gap is told.
  action gapStop: bool =
    vinit.then(vpublish).then(vhours(50)).then(vpublish).then(vmove).then(vrsDecide).then(vrsStop)
      .then(vhours(30)).then(vrsDecide).then(vrsStop).then(vrsDecide).then(vrsList).then(vfanAll)

  // An agent that slept through its move signs in after 100 hours. Message 1 at hour 0, the move, 2 at hour 40, 3 at
  // hour 80; at hour 100 the first list: the record, the copies and the word name no move, so it is the first, with
  // `from`; 1 has ended (a gap), 2 and 3 are copied and read.
  action sleeper: bool =
    vinit.then(vpublish).then(vleave).then(vmove).then(vhours(40)).then(vpublish).then(vhours(40)).then(vpublish)
      .then(vhours(20)).then(vreturn).then(vrsDecide).then(vrsList).then(vfanAll).then(vreadOr).then(vreadOr)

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

  // Fan-out stands still; the agent's first list stands and its host saves the word; the log and the records come back
  // from a backup after the move and before the list. The word names the old log's identity, so it does not count: the
  // next list is the first again, with `from` under the old identity, and 1 to 3 are copied. The restore ends the
  // owner's work, and a new owner takes over.
  action restoreFirst: bool =
    vinit.then(vpublish).then(vpublish).then(vpublish).then(vmove).then(vbackup).then(vrsDecide).then(vrsList)
      .then(vsave).then(vrestore).then(vtakeover).then(vstate(Set("A"))).then(vrsDecide).then(vrsList).then(vfanAll)

  // The backup is from before the move's start. Message 1, the backup, 2 and 3, which the old side delivers; the move
  // from 3; the log comes back with 1 alone, so a new message takes number 2 and the list 3, with `from` 3 under the
  // old identity. Fan-out begins at the restored end (1), and copies the new message.
  action restoreBeforeMove: bool =
    vinit.then(vpublish).then(vbackup).then(vpublish).then(vpublish).then(vdeliverOld).then(vdeliverOld)
      .then(vdeliverOld).then(vmove).then(vrestore).then(vtakeover).then(vpublish).then(vrsDecide).then(vrsList)
      .then(vfanAll)
  // A void note voids the row's stay (k5-short): A's messages 1 and 2 around the move; the record write, the backup,
  // B's message 3, the first list (4) with `from` 0; a new owner writes the mark by it. The log comes back with 1 and 2
  // alone, and the row's list is gone; the next list (3) is the first again, and the read service tells the gap from
  // the restored end up to it. Until fan-out begins again, the slice passes the owed 1 and 2 with no copy, and no
  // property counts them as passed. Then fan-out takes the start of list 3 at 0, and copies both.
  action restoreStay: bool = vinit.then(vstop).then(vpublish).then(vmove).then(vpublish).then(vrsDecide).then(vbackup)
    .then(vpublishOn("B")).then(vrsList).then(vtakeover).then(vfollowStep).then(vrestore).then(vtakeover)
    .then(vstate(Set("A"))).then(vrsDecide).then(vrsList)
  // Line (3)'s exception: A's message 1, a backup from before the move, the move's first list (2) with `from` 0, and
  // fan-out copies 1. The log and the records come back from the backup: the record names no move, but the newest copy
  // does, so line (3) is right with no fault, and list 3 has no `from`; the gap up to it is told. A's message 2 of the
  // new log lies below list 3 and gets no copy (MovedStandingCopied's exception); 1 keeps its copy.
  action lineThree: bool = vinit.then(vpublish).then(vbackup).then(vtoNew).then(vfanAll).then(vrestore)
    .then(vtakeover).then(vpublish).then(vstate(Set("A"))).then(vrsDecide).then(vrsList).then(vfanAll)
  // A restore brings back a stay's copy with none of its lists: the move with A; B's message 1 and A's 2; a backup; the
  // first list (3, A) with `from` 0, whose start fan-out takes, and the copy of 2; lists 4 and 6. The log comes back
  // with 1 and 2 alone; the session follows B, the record makes list 3 (A, B) the first again with `from` 0, and the
  // gap from the restored end is told. The note is void, so fan-out begins again at 0. Copy 2 was made under the
  // earlier log identity and gives no floor, so fan-out copies 1 and 2: after the restore nobody knows when B was
  // followed, and the list counts from the move's start for all its topics.
  action restoredMoreTopics: bool = vinit.then(vbucketLost).then(vtakeover).then(vmove).then(vhours(40))
    .then(vrsDecide).then(vpublishOn("B")).then(vrsStop).then(vrsDecide).then(vpublishOn("A")).then(vbackup)
    .then(vleave).then(vsliceStep).then(vrsList).then(vsliceStep).then(vstop).then(vtakeover).then(vreturn)
    .then(vfollowStep).then(vrsClose).then(vfollowStep).then(vbackStep).then(vsliceStep).then(vbackStep)
    .then(vrsDecide).then(vbackStep).then(vrsList).then(vpublishOn("B")).then(vsave).then(vsliceStep)
    .then(vstate(Set("A"))).then(vsliceStep).then(vrsDecide).then(vrsList).then(vrestore).then(vstate(Set("A", "B")))
    .then(vrsDecide).then(vsave).then(vtakeover).then(vhours(40)).then(vrsList).then(vsliceStep).then(vrsClose)
    .then(vsave).then(vfollowStep).then(vfollowStep)

  // The second list of a stay (a renewal) is written while the slice is behind both; the first is replaced on the list
  // subject, but still counts for its 72 hours, so the slice takes the start place from it: 1 to 3 are copied.
  action renewedBehind: bool =
    vinit.then(vpublish).then(vpublish).then(vpublish).then(vtoNew).then(vstate(Set("A"))).then(vrsDecide)
      .then(vrsList).then(vfanAll)
  // The first list no longer stands: the agent states its next list at once and is away; A's message 2 comes at hour
  // 10, and the second list (3, which keeps `from`) then. At hour 75 the first list, replaced at hour 0, has ended,
  // while 2 has not: the slice meets the second list alone, and copies 2 from its start place.
  action renewedAged: bool =
    vinit.then(vtoNew).then(vstate(Set("A"))).then(vleave).then(vhours(10)).then(vpublish).then(vrsDecide)
      .then(vrsList).then(vhours(65)).then(vfanAll)

  // A quiet agent follows A; a message of B (1) before its move, its first list (2), another of B (3); then it follows
  // B (list 4, which keeps `from`), and a third of B (5) comes. The row's note names the move, so fan-out takes no
  // start place again: only 5 is copied.
  action followLater: bool =
    vinit.then(vpublishOn("B")).then(vtoNew).then(vsave).then(vfanAll).then(vpublishOn("B"))
      .then(vstate(Set("A", "B"))).then(vrsDecide).then(vrsList).then(vsave).then(vfanAll)
      .then(vpublishOn("B")).then(vfanAll)

  // B's message 1 predates its follow; A's message 2 is owed. Fan-out marks from 0 by first list 3 (A), but has not
  // written its note when list 4 (A, B) lands. The takeover reads list 3, which counts at the slice's place, keeps the
  // mark's list below 4, then uses list 4 from 4 on.
  action followBetweenMarkNote: bool =
    vinit.then(vpublishOn("B")).then(vpublish).then(vtoNew).then(vsave)
      .then(vsliceStep).then(vsliceStep).then(vsliceStep).then(vfollowStep)
      .then(vstate(Set("A", "B"))).then(vrsDecide).then(vrsList)
      .then(vstop).then(vtakeover).then(vfollowStep).then(vfollowStep)
      .then(vbackStep).then(vbackStep).then(vbackStep).then(vsliceStep)
  // The same where the first list no longer stands when the new owner reads: fan-out marks from 0 by list 1 (A); the
  // agent follows B and is away; B's message 2 and A's 3 come at hour 5, and list 4 (A, B) then. The owner stops
  // before its note; at hour 75 list 1 has ended, so the new owner reads list 4 alone and takes the start place again,
  // and the mark keeps its list (A) below 4: 2 is not copied, 3 is.
  action followAged: bool =
    vinit.then(vtoNew).then(vsliceStep).then(vfollowStep).then(vstate(Set("A", "B"))).then(vleave).then(vhours(5))
      .then(vpublishOn("B")).then(vpublish).then(vrsDecide).then(vrsList).then(vstop).then(vhours(70))
      .then(vtakeover).then(vcatchUp).then(vfanAll)
}
