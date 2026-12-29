// -*- mode: Bluespec; -*-
/// Scripted orders of events of fan-out, the role service and the read service. Each run but the first and the two of a handover is the order that one planted fault needs: the
/// rule refuses it here, and the patch in faults/ that manifest.json names with the run lets it
/// through and breaks the property that the run ends on.
module suspended_marks_test {
  import suspended_marks.* from "./suspended_marks"
  import suspended_marks_acts.* from "./suspended_marks_acts"

  run suspendFreezesAfterBothAnswersTest = from(ready).then(marks("P")).then(hearsBoth("P"))
    .expect(w.marks.get("a").st == "stands" and w.records.get("a").st == "suspending")
    .then(answers("F")).then(hearsBoth("P"))
    .expect(w.records.get("a").st == "suspended" and frozenMissedNothing)

  // A message lies in the log before the mark. Fan-out has not copied it yet.
  run answerBeforeTheLogsLastMessageTest = from(ready).then(do(publish(w, "a"))).then(freezes("P"))
    .expect(frozenMissedNothing)

  // A copy waits, and fan-out lost its own store, which knew the number of that copy.
  run answerWithoutTheNewestNumberTest = from(ready).then(mails).then(loses("fanout"))
    .then(do(takeOver(w, "F"))).then(do(copy(w, "F"))).then(freezes("P"))
    .expect(frozenMissedNothing)

  // F stops between the copy and its answer, and G takes the slice. G has asked for the marks before the

  // start of its slice, or learns of the mark after it.
  run sliceStartsWithoutComparisonTest = from(asleep).then(do(ask(w, "G"))).then(mails)
    .then(do(stop(w, "F"))).then(do(takeOver(w, "G"))).then(rests)
    .expect(frozenHearsMail)
  run answeredMarkIsNotComparedTest = from(asleep).then(mails)
    .then(do(stop(w, "F"))).then(do(takeOver(w, "G"))).then(rests)
    .expect(frozenHearsMail)

  // A message is copied after F judged that nothing waits, and before F writes it.
  run answerNamesALaterCopyTest = from(ready).then(marks("P")).then(do(look(ask(w, "F"), "F", "a")))
    .then(steps("F", 3)).then(mails).then(steps("F", 1)).then(whole(judge(compareRoles(w), "a"), "judge"))
    .then(hearsBoth("P")).then(rests)
    .expect(frozenHearsMail)

  // F judged that nothing waits, and pauses before it writes that. G takes the slice and copies a message. F's answer
  // lands before G looks.
  run lateAnswerBeforeTheNextOwnersLookTest = from(ready).then(marks("P")).then(do(look(ask(w, "F"), "F", "a"))).then(steps("F", 3))
    .then(do(takeOver(w, "G"))).then(do(publish(w, "a"))).then(do(copy(w, "G"))).then(steps("F", 1))
    .then(whole(judge(compareRoles(w), "a"), "judge")).then(hearsBoth("P"))
    .expect(w.mail.get("a").st == "none" and w.records.get("a").st == "suspended")
    .then(do(slicePrompt(w)))
    .expect(w.mail.get("a").st == "waits")
    .then(rests)
    .expect(frozenHearsMail and wakesBeforeTheMinute)

  // F's answer comes after G's. Its revision has moved.
  run lateAnswerAfterTheNextOwnersTest = from(ready).then(marks("P")).then(do(look(ask(w, "F"), "F", "a"))).then(steps("F", 3))
    .then(do(takeOver(w, "G"))).then(do(publish(w, "a"))).then(do(copy(w, "G"))).then(looks("G"))
    .then(steps("F", 1)).then(rests)
    .expect(wakesBeforeTheMinute)

  // The same, but G has judged that mail waits when F's answer lands, so G's write is refused.
  run lateAnswerUnderTheNextOwnersWriteTest = from(ready).then(marks("P")).then(do(look(ask(w, "F"), "F", "a"))).then(steps("F", 3))
    .then(do(takeOver(w, "G"))).then(do(publish(w, "a"))).then(do(copy(w, "G"))).then(do(look(ask(w, "G"), "G", "a"))).then(steps("G", 3))
    .then(steps("F", 1)).then(whole(judge(compareRoles(w), "a"), "judge")).then(hearsBoth("P"))
    .expect(w.mail.get("a").st == "none" and w.records.get("a").st == "suspended")
    .then(steps("G", 1)).then(rests)
    .expect(frozenHearsMail and wakesBeforeTheMinute)

  // F has judged a mark whose key is empty. G answers that mark, the mark ends, and G removes the answer. F's answer
  // lands once the marker of that removal has gone too.
  run lateAnswerAfterARemovalTest = from(ready).then(marks("P")).then(do(look(ask(w, "F"), "F", "a"))).then(steps("F", 3))
    .then(do(takeOver(w, "G"))).then(looks("G")).then(gives("P")).then(asks("P", "mark")).then(looks("G"))
    .expect(w.mail.get("a").st == "missing" and w.marks.get("a").st == "ended").then(do(expireMarker(w, "a")))
    .then(steps("F", 1))
    .expect(w.mail.get("a").st == "none" and w.mail.get("a").id != 0)
    .then(rests)
    .expect(frozenHearsMail and wakesBeforeTheMinute and startsForCause)

  // The servers lose "waits since" before the owner has heard it.
  run lostWakeNeverReadBackTest = from(asleep).then(mails).then(looks("F")).then(do(loseAnswer(w, "a"))).then(rests)
    .expect(frozenHearsMail)

  // The mailbox is lost and counts from 1 again. The agent's place has ended by age.
  run answerNamesNoStoresTest = from(asleep).then(do(expirePlace(w, "a"))).then(loses("mailbox")).then(rests)
    .expect(startsAfterLoss)

  // Fan-out's store and the mailbox are lost together, and fan-out answers the mark anew before the

  // owner looks.
  run newAnswerCountsAsTheOldOneTest = from(asleep).then(do(expirePlace(w, "a"))).then(mails)
    .then(do(lose(w, Set("fanout", "mailbox")))).then(rests)
    .expect(startsAfterLoss)

  // The agent handled one copy and slept through a loss of the mailbox. The first copy of the new

  // mailbox has the number of the handled one.
  run placeNamesNoMailboxTest = from(ready).then(mails).then(do(handle(w, "a"))).then(freezes("P"))
    .then(loses("mailbox")).then(do(settle(w))).then(mails).then(freezes("P"))
    .expect(frozenMissedNothing)

  // A role message is on its way while the owner marks and freezes.
  run roleMessageAfterTheMarkWasReadTest = from(ready).then(do(send(w, "a"))).then(steps("send", 2)).then(freezes("P"))
    .then(steps("send", 4)).then(rests)
    .expect(frozenHearsMail)

  // Fan-out comes to the first agent's end. The second agent signs in and is marked before F goes on.
  run ownEndReadBeforeTheMarkTest = from(ready).then(whole(leave(w, "a"), "leave")).then(do(look(lookAt(w, "F", Set("a")), "F", "a")))
    .then(do(newAgent(w, "P"))).then(whole(signIn(w, "a"), "sign")).then(marks("P")).then(do(copy(w, "F"))).then(steps("F", 4))
    .expect(lateEndHarmless)

  // Fan-out has decided to end the first agent's mark. The store is lost and made again, and the second agent is marked in it
  // before that end arrives.
  run endFromALostStoreTest = from(ready).then(marks("P")).then(whole(leave(w, "a"), "leave")).then(do(copy(w, "F")))
    .then(do(forward(look(lookAt(w, "F", Set("a")), "F", "a"), "F", 3)))
    .then(loses("marks")).then(learns("P")).then(gives("P")).then(closes("P")).then(asks("P", "mark")).then(settles("P"))
    .then(do(newAgent(w, "P"))).then(whole(signIn(w, "a"), "sign")).then(marks("P"))
    .expect(w.marks.get("a").st == "stands" and w.marks.get("a").gen == 2 and w.ops.get("F").verdict == "ended")
    .then(steps("F", 1))
    .expect(lateEndHarmless and w.marks.get("a").st == "stands")

  // The session ends its list while a message from before its mark lies in the log. Fan-out ends the mark without
  // waiting for that message, and copies it after that.
  run markEndsBeforeTheLogIsReadTest = from(ready).then(do(publish(w, "a"))).then(marks("P")).then(whole(leave(w, "a"), "leave"))
    .then(do(look(ask(w, "F"), "F", "a"))).then(steps("F", 4))
    .expect(w.marks.get("a").st == "ended" and w.seen.contains("markEndsBeforeTheLogIsRead"))
    .then(do(copy(w, "F"))).then(rests)
    .expect(lateEndHarmless and endHolds and frozenHearsMail)

  // The first agent's end is sent again after the second agent has signed in and is marked.
  run ownEndNamesNoSignInTest = from(second).then(marks("P")).then(whole(leave(w, "a"), "leave"))
    .then(do(copy(w, "F"))).then(looks("F"))
    .expect(lateEndHarmless)

  // The log comes back from a backup in which the first agent's end is the last entry.
  run ownEndOfALostLogTest = from(second).then(freezes("P")).then(do(restoreLog(w))).then(looks("F"))
    .expect(lateEndHarmless)

  // A slice starts on a process that knows no mark, while the store of marks has no leader.
  run sliceStartsWithoutTheMarksTest = from({ ...asleep, isMute: true }).then(do(stop(w, "F"))).then(do(takeOver(w, "G")))
    .then(do(publish(w, "a"))).then(do(copy(w, "G"))).then(rests)
    .expect(frozenHearsMail)

  // The read service judges a silent session while the owner is down after a loss.
  run renewalIgnoresAnUnknownMarkTest = from(asleep).then(do(ageList(lose(w, Set("marks")), "a")))
    .then(whole(renew(w, "a"), "renew")).then(do(expireEntry(w, "a")))
    .expect(listStays)

  // This start is reached as its description says: P's end of the first mark is under way, and two marks have come after that one.
  run overtakenBeginsAsItSaysTest = from(overtaken).expect(w.ops.get("P").at == 2 and w.ops.get("P").id == 1 and w.marks.get("a").st == "stands" and
    w.marks.get("a").id == 3 and w.mail.get("a").st == "none" and w.mail.get("a").id == 3 and w.roles.get("a").st == "none" and w.roles.get("a").id == 3 and
    w.oldMarks.get("a").filter(m => m.st == "ended").map(m => m.id) == Set(1, 2))

  // The same, and nobody can decode the mark.
  run renewalKeepsAListBesideADamagedMarkTest = from(asleep).then(do(ageList(damage(w, "a"), "a"))).then(whole(renew(w, "a"), "renew"))
    .then(do(expireEntry(w, "a"))).expect(listStays)

  // The list of a suspended agent ends by the log's age: the read service was down for so long, or it had
  // judged the silent session before the mark was set.
  run listEndsInAnOutageTest = from(asleep).then(do(stop(w, "D"))).then(do(expireEntry(ageList(w, "a"), "a")))
    .expect(w.lists.get("a").st == "missing" and w.records.get("a").st == "suspended" and listStays)
    .then(rests)
    .expect(frozenHearsMail)
  run listJudgedBeforeTheMarkTest = from(ready).then(do(ageList(goSilent(w, "a"), "a"))).then(whole(renew(w, "a"), "renew"))
    .then(freezes("P")).then(do(expireEntry(w, "a")))
    .expect(w.lists.get("a").st == "missing" and w.records.get("a").st == "suspended" and listStays)
    .then(rests)
    .expect(frozenHearsMail)

  // The log comes back from a backup without the session's newest list. The agent has not heard of it.
  run listOfALostLogCountsTest = from(ready).then(do(restoreLog(w))).then(do(copy(w, "F"))).then(freezes("P")).then(rests)
    .expect(frozenHearsMail)

  // The mail of a session goes to the one that replaced it. The entry that says so takes the session's list away, and
  // repeats an end that the session wrote itself.
  pure def handOver(x: World, s: str): World = if (x.lists.get(s).st != "list") x else { ...x, lists: x.lists.set(s, NO_ENTRY) }
  run markOverAHandoverWaitsTest = from(ready).then(do(handOver(w, "a"))).then(freezes("P"))
    .expect(w.mail.get("a").st == "waits" and w.records.get("a").st == "running")
  run markOverAHandoverOfAnEndEndsTest = from(ready).then(whole(leave(w, "a"), "leave")).then(do(handOver(w, "a")))
    .then(do(copy(w, "F"))).then(marks("P")).then(looks("F"))
    .expect(w.marks.get("a").st == "ended" and w.mail.get("a").st == "missing" and endHolds and lateEndHarmless)
}
