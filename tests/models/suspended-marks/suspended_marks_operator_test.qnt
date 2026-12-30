// -*- mode: Bluespec; -*-
/// Scripted orders of events of an operator, who ends a suspend or says that an owner is gone, as in suspended_marks_owner_test.qnt.
module suspended_marks_operator_test {
  import suspended_marks.* from "./suspended_marks"
  import suspended_marks_acts.* from "./suspended_marks_acts"

  // The operator. The servers show an older mark, and an end by an operator names that one. It still ends the suspend.
  run operatorEndsWhateverStandsTest = sleepsBesideALateEnd.then(whole(operatorEnds(w, "a"), "O")).then(asks("Q", "mark"))
    .expect(w.records.get("a").st == "starting" and w.marks.get("a").st == "ended")
    .then(resumes("Q"))
    .expect(not(kept(w, "a")) and w.marks.get("a").word == 0)
  // An operator ends the mark after the first answer to it, and the second one freezes the agent before its owner sees that. The
  // servers lose that end. The mark stands again with both its answers, and the agent sleeps on until mail comes.
  run endLostRightAfterTheFreezeTest = from(ready).then(do(suspend(w, "P"))).then(asks("P", "mark")).then(answers("F")).then(asks("P", "mail"))
    .then(whole(operatorEnds(w, "a"), "O")).then(asks("P", "roles")).expect(w.records.get("a").st == "suspended").then(do(loseQuietly(w, "a")))
    .then(rests).expect(w.broken == Set() and settle(w).records.get("a").st == "suspended")
  run operatorEndsALostMarkTest = from(alone).then(do(loseTwice(w))).then(do({ ...w, marks: w.marks.set("a", NO_MARK) })).then(whole(operatorEnds(w, "a"), "O")).then(asks("P", "mark"))
    .expect(w.records.get("a").st == "starting" and not(kept(w, "a")))
  // The servers lose the owner's own end and the mark of the next suspend. The operator's end shows again, and is answered.
  run operatorsEndCountsOnceTest = from(ready).then(freezes("P")).then(whole(operatorEnds(w, "a"), "O")).then(asks("P", "mark")).then(resumes("P")).then(clears("P"))
    .expect(isAtRest(w.records.get("a")))
    .then(marks("P")).then(do(copy(w, "F"))).then(answers("F")).then(hearsBoth("P")).then(do(loseTwice(w)))
    .expect(w.marks.get("a").word > 0 and w.records.get("a").st == "suspended")
    .then(asks("P", "mark"))
    .expect(w.marks.get("a").st == "stands")
  run operatorsEndAtRestIsAnsweredTest = from(ready).then(whole(operatorEnds(w, "a"), "O")).then(asks("P", "mark"))
    .expect(w.marks.get("a").st == "ended" and w.marks.get("a").word == 0)
    .then(settles("P"))
    .expect(isAtRest(w.records.get("a")))
  // P stops between its note of the operator's end and its own. Q still owes that end.
  run operatorsEndIsNotedBeforeItIsAnsweredTest = from(ready).then(whole(operatorEnds(w, "a"), "O")).then(do(forward(lookAtMark(w, "P", w.marks.get("a")), "P", 1)))
    .expect(isOwed(w.records.get("a")) and w.records.get("a").word == w.marks.get("a").word)
    .then(do(suspend(w, "Q")))
    .expect(isOwed(w.records.get("a")))
    .then(asks("Q", "mark"))
    .expect(w.marks.get("a").word == 0)
  // P writes its own end over the operator's and stops. The time of that one is in the record all the same.
  run operatorsTimeIsKeptBeforeTheWriteTest = from(ready).then(whole(operatorEnds(w, "a"), "O"))
    .then(do(forward(lookAtMark(w, "P", w.marks.get("a")), "P", 2))).then(do(drop(w, "P")))
    .expect(isOwed(w.records.get("a")) and w.marks.get("a").word == 0)
    .then(asks("Q", "mark")).then(settles("Q")).then(freezes("Q"))
    .then(whole(lookAtMark(w, "Q", w.oldMarks.get("a").fold(NO_MARK, (last, m) => if (m.word > 0) m else last)), "Q"))
    .expect(w.records.get("a").st == "suspended" and w.marks.get("a").st == "stands")
  // The key shows the end of an earlier suspend, since the servers have lost the mark. The operator ends this one too.
  run operatorEndsBesideAnEarlierEndTest = from(ready).then(freezes("P")).then(do(wake(w, "a"))).then(resumes("P")).then(clears("P"))
    .then(marks("P")).then(do(copy(w, "F"))).then(answers("F")).then(hearsBoth("P")).then(do(loseQuietly(w, "a"))).then(goesDown)
    .expect(w.records.get("a").st == "suspended" and w.marks.get("a").st == "ended")
    .then(whole(operatorEnds(w, "a"), "O")).then(do(start(w, "P"))).then(learns("P")).then(asks("P", "mark"))
    .expect(w.records.get("a").st == "starting" and w.marks.get("a").st == "ended")
  // The operator runs the command twice before a service has read the first end.
  run operatorEndsTwiceTest = from(asleep).then(goesDown).then(whole(operatorEnds(w, "a"), "O")).then(whole(operatorEnds(w, "a"), "O"))
    .then(answers("F"))
    .expect(w.mail.get("a").st == "missing" and w.roles.get("a").st == "missing")
  // The record comes back from before the suspend, and the agent runs again. Its owner's end over the operator's still ends
  // the mark that the answers name.
  run operatorsEndKeepsItsMarkTest = from(asleep).then(do(forgotten(w)))
    .then(whole(operatorEnds(w, "a"), "O")).then(asks("P", "mark")).then(answers("F"))
    .expect(w.marks.get("a").word == 0 and w.mail.get("a").st == "missing" and w.roles.get("a").st == "missing")
  // P is about to write the first mark of a suspend over the owner's last end. The servers lose that end without a word, and give its
  // number to an operator's end. The mark lands on that one, so the suspend goes on. It is one like any other.
  run markOnTheNumberOfAnOperatorsEndTest = from(asleep).then(resumesFrom("P")).then(clears("P")).expect(isAtRest(w.records.get("a")))
    .then(do(suspend(w, "P"))).then(do(forward(ownerLook(w, "P", "mark"), "P", 1)))
    .expect(w.ops.get("P").verdict == "mark").then(do(loseQuietly(w, "a"))).then(whole(operatorEnds(w, "a"), "O"))
    .expect(w.marks.get("a").st == "ended" and w.marks.get("a").rev == w.ops.get("P").mark.rev).then(do(through(w, "P")))
    .expect(w.marks.get("a").st == "stands" and w.marks.get("a").id == w.records.get("a").id).then(rests).expect(w.broken == Set())
  // The same, and Q has read and saved the operator's end before the mark lands on it. The suspend is over all the same.
  run savedEndOutlastsAMarkOnItsNumberTest = from(asleep).then(resumesFrom("P")).then(clears("P"))
    .then(do(suspend(w, "P"))).then(do(forward(ownerLook(w, "P", "mark"), "P", 1))).then(do(loseQuietly(w, "a"))).then(whole(operatorEnds(w, "a"), "O"))
    .then(asks("Q", "mark")).then(do(through(w, "P"))).expect(w.marks.get("a").st == "stands" and w.mustEnd.contains("a")).then(rests).expect(w.broken == Set())
  // P is about to write the only mark of a suspend that Q gives up. The servers lose the owner's end that P has read, and give its number to
  // Q's end of that mark. The mark lands on it, and the owner ends it once its reader brings it.
  run markOnTheNumberOfItsOwnEndTest = from(ready).then(whole(operatorEnds(w, "a"), "O")).then(asks("P", "mark")).then(settles("P")).expect(isAtRest(w.records.get("a")))
    .then(do(suspend(w, "P"))).then(do(forward(ownerLook(w, "P", "mark"), "P", 1))).then(do(giveUp(w, "Q"))).then(do(loseQuietly(w, "a"))).then(asks("Q", "mark"))
    .expect(w.marks.get("a").st == "ended" and w.marks.get("a").id == w.ops.get("P").id and w.marks.get("a").rev == w.ops.get("P").mark.rev).then(do(through(w, "P")))
    .expect(w.marks.get("a").st == "stands" and w.records.get("a").st == "running" and w.strays == Set("a")).then(rests).expect(w.broken == Set())
    .then(do({ ...w, isDeaf: true })).then(rests).expect(w.broken == Set())
  // The operator ends a suspend that has no mark yet: before any process has looked, and while one has its first mark to write.
  run operatorEndsBeforeTheFirstMarkTest = from(ready).then(do(suspend(w, "P"))).then(whole(operatorEnds(w, "a"), "O")).then(asks("P", "mark"))
    .expect(isOwed(w.records.get("a")) and w.marks.get("a").st == "ended")
    .then(rests)
    .expect(w.broken == Set())
  run operatorEndsBeforeTheFirstWriteTest = from(ready).then(do(suspend(w, "P"))).then(do(forward(ownerLook(w, "P", "mark"), "P", 1))).then(whole(operatorEnds(w, "a"), "O")).then(do(through(w, "P")))
    .expect(w.marks.get("a").st == "ended")
    .then(asks("Q", "mark"))
    .expect(isOwed(w.records.get("a")))
    .then(rests)
    .expect(w.broken == Set())

  // The operator's end lets the role go. The record comes back from before the suspend, and its owner stops between its own end and
  // the save. Both ends are gone by age when it writes its end again. That one takes nothing back, and a late suspend takes effect.
  run ownersEndAfterBothAreGoneTakesNoRoleBackTest = from(asleep).then(whole(operatorEnds(w, "a"), "O")).then(do(restoreRecord(w, "a", "running", true)))
    .then(do(forward(ownerLook(w, "P", "mark"), "P", 2))).expect(w.marks.get("a").word == 0 and isOwed(w.records.get("a")))
    .then(do(drop(w, "P"))).then(do(expireEnd(w, "a"))).then(do(forward(ownerLook(w, "P", "mark"), "P", 1))).then(rests).expect(w.broken == Set())

  // An operator says that the owner is gone. That takes its answers along, and an owner that comes back starts its agents.
  run ownerThatIsGoneLeavesNoAnswerTest = from(asleep).then(loses("marks")).then(goesDown).then(answers("F"))
    .expect(w.mail.get("a").st == "none")
    .then(whole(operatorCloses(w), "O")).then(answers("F"))
    .expect(w.mail.get("a").st == "missing" and w.roles.get("a").st == "missing" and answerStays)
    .then(do(start(w, "P"))).then(learns("P")).then(asks("P", "mail"))
    .expect(w.records.get("a").st == "starting")
    .then(asks("P", "mark")).then(closes("P"))
    .expect(not(w.complete.get("a").gone))

  // The owner is back and has not seen that word yet, as with a look at a server that is behind. No answer freezes its agent.
  // Once the word is gone, the agent freezes, and what is left of a lost mark wakes it.
  run noAgentFreezesWhileItsOwnerCountsAsGoneTest = from(ready).then(goesDown).then(whole(operatorCloses(w), "O"))
    .then(do(start(w, "P"))).then(learns("P")).then(marks("P")).then(answers("F")).then(hearsBoth("P"))
    .expect(w.marks.get("a").st == "stands" and w.mail.get("a").st == "missing" and w.roles.get("a").st == "missing")
    .then(closes("P")).then(answers("F")).then(hearsBoth("P"))
    .expect(w.records.get("a").st == "suspended")
    .then(do(loseQuietly(w, "a"))).then(goesDown).then(mails).then(answers("F"))
    .expect(w.mail.get("a").st == "waits" and answerStays)
  // The servers lose a mark that was set under that word, and the word then takes each answer away. So no agent may sleep on an answer from
  // under it: nobody would wake it for mail that comes.
  run noWakeGoesUnderThatWordTest = from(ready).then(goesDown).then(whole(operatorCloses(w), "O"))
    .then(do(start(w, "P"))).then(learns("P")).then(marks("P")).then(answers("F")).then(hearsBoth("P")).then(goesDown)
    .then(do(loseQuietly(w, "a"))).then(answers("F")).expect(w.marks.get("a").st == "missing" and w.complete.get("a").gone)
    .then(mails).then(answers("F")).expect(not(frozen(w, "a")) or w.mail.get("a").st == "waits")
  // Its agent's mark was set in a store that was lost, so `complete` could not name this one by itself.
  run ownerThatIsBackSaysSoAtOnceTest = from(asleep).then(loses("marks")).then(goesDown).then(whole(operatorCloses(w), "O"))
    .then(do(start(w, "P"))).then(learns("P")).then(closes("P"))
    .expect(not(w.complete.get("a").gone) and w.complete.get("a").store == w.ids.get("marks") and w.records.get("a").st == "suspended")
}
