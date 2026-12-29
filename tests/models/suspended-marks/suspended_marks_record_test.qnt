// -*- mode: Bluespec; -*-
/// Scripted orders of events of the owner's record, which can come back from before a suspend, and of the answers that it waits for, as in suspended_marks_owner_test.qnt.
module suspended_marks_record_test {
  import suspended_marks.* from "./suspended_marks"
  import suspended_marks_acts.* from "./suspended_marks_acts"

  // The owner's records come back from a backup, and the agent sleeps.
  action comesBack(st: str): bool = do(restoreRecord(w, "a", st, false))
  run restoredBesideItsMarkTest = from(asleep).then(comesBack("running")).then(mails).then(asks("P", "mark"))
    .expect(kept(w, "a") and w.records.get("a").st == "starting")
    .then(resumes("P"))
    .expect(w.marks.get("a").st == "ended").then(rests).expect(w.broken == Set())
  // The marks are lost as well, so no look finds anything. No claim takes the role before the mark stands again.
  run restoredWithoutItsMarkTest = from(asleep).then(loses("marks")).then(comesBack("running")).then(learns("P")).then(closes("P")).then(claims)
    .expect(markedKeepsRole and w.records.get("a").st == "starting")
    .then(asks("P", "mark")).expect(kept(w, "a")).then(rests).expect(w.broken == Set())
  // The agent runs before the owner's own end goes over the operator's, and no mark goes there.
  run restoredWithAnUnwrittenMarkTest = from(asleep).then(loses("marks")).then(comesBack("running")).then(learns("P")).then(learns("Q"))
    .then(do(compareAgent(w, "P"))).then(do(forward(ownerLook(w, "P", "mark"), "P", 1))).then(closes("Q")).then(do(stop(w, "P"))).then(claims)
    .expect(markedKeepsRole and w.records.get("a").open > 0)
  run restoredAfterAnOperatorsEndTest = from(asleep).then(goesDown).then(whole(operatorEnds(w, "a"), "O")).then(comesBack("running")).then(mails)
    .then(do(start(w, "P"))).then(learns("P")).then(asks("P", "mark")).then(settles("P"))
    .expect(w.records.get("a").st == "starting" and w.records.get("a").isEnded and w.marks.get("a").stays)
    .then(resumes("P"))
    .expect(w.marks.get("a").st == "ended" and not(w.marks.get("a").stays) and isOwedNothing(w.records.get("a")))
    .then(rests).expect(w.broken == Set())
  // The record is from after the mark and from before the answers.
  run restoredToItsBeginningTest = from(asleep).then(comesBack("suspending")).then(mails).then(do(compareAgent(w, "P"))).then(asks("P", "mark"))
    .expect(kept(w, "a") and w.records.get("a").st == "starting")
    .then(resumes("P")).expect(w.marks.get("a").st == "ended").then(rests).expect(w.broken == Set())
  run restoredToItsBeginningAndGivenUpTest = from(asleep).then(comesBack("suspending")).then(mails).then(gives("P")).then(asks("P", "mark"))
    .expect(kept(w, "a") and w.records.get("a").st == "starting")
    .then(rests).expect(w.broken == Set())
  // The runtime carries a suspend out that is from before the restore.
  // The marks are lost as well, and the runtime gives no answer. Nobody knows that the agent sleeps, so complete waits.
  run restoredWhileTheRuntimeIsSilentTest = from(asleep).then(loses("marks")).then(comesBack("running")).then(do({ ...w, isBlind: true }))
    .then(learns("P")).then(asks("P", "mark")).then(closes("P")).then(claims)
    .expect(markedKeepsRole and isAtRest(w.records.get("a")) and w.complete.get("a").store != w.ids.get("marks"))
    .then(rests).expect(w.broken == Set())
  run suspendFromBeforeTheRestoreTest = from(asleep).then(do(restoreRecord(w, "a", "running", true))).then(asks("P", "mark"))
    .then(reportsTo("P")).then(asks("P", "mark")).then(clears("P"))
    .expect(isAtRest(w.records.get("a")) and not(frozen(w, "a")))
    .then(do(doze(w, "a"))).then(mails).then(rests).expect(w.broken == Set())

  // The owner owes the end of the last mark. A server that is behind shows an earlier one, which the record notes beside it.
  run earlierMarkKeepsTheOwedEndTest = from(alone).then(do(wake(w, "a"))).then(do(startAgent(w, "P")))
    .then(whole(signIn(w, "a"), "sign")).then(do(seeAgent(w, "P")))
    .then(whole(lookAtMark(w, "P", { ...NO_MARK, st: "stands", id: 1, gen: 1, rev: 1 }), "P"))
    .expect(w.records.get("a").id == alone.records.get("a").id and w.records.get("a").found == 1 and w.records.get("a").mustReport)
    .then(asks("P", "mark")).expect(kept(w, "a"))
    .then(reportsTo("P")).then(asks("P", "mark"))
    .expect(w.marks.get("a").st == "ended" and w.records.get("a").isOver and w.records.get("a").found == 0)
    .then(rests).expect(w.broken == Set())
  // The mark that stands is one of an earlier record. The end of the record's own mark takes its place, since an answer can
  // wait for that one.
  run owedEndTakesThePlaceOfAnotherMarkTest = from({ ...asleep, records: asleep.records.setBy("a", r => { ...rest(r), st: "running", id: 9, drains: true }), sleeping: Set("b") })
    .then(asks("P", "mark")).expect(w.records.get("a").found > 0 and kept(w, "a"))
    .then(reportsTo("P")).then(asks("P", "mark"))
    .expect(w.marks.get("a").st == "ended" and w.marks.get("a").id == 9 and w.records.get("a").isOver and w.records.get("a").found == 0)
    .then(rests).expect(w.broken == Set())
  // The record comes back from before the suspend, and the agent runs again. A look at a server that is behind finds no mark, and the
  // answer to the one that stands. The end of that mark waits for the report all the same.
  run markOfAnUnknownAnswerWaitsForTheReportTest = from(asleep).then(do(forgotten(w))).then(asks("P", "mail"))
    .then(whole(lookAtMark(w, "P", NO_MARK), "P")).then(asks("P", "mark")).expect(w.broken == Set())
    .then(reportsTo("P")).then(asks("P", "mark")).then(rests).expect(w.broken == Set() and settle(w).mail.get("a").st == "missing")
  // The key shows an earlier end, and an answer waits for it. The owner writes the end that it owes only after that answer has gone.
  run endThatAnAnswerWaitsForStaysTest = from({ ...asleep, records: asleep.records.setBy("a", r => { ...rest(r), st: "running", id: 9, drains: true }),
      marks: asleep.marks.setBy("a", m => { ...m, st: "ended" }), sleeping: Set("b") })
    .then(asks("P", "mark")).expect(w.marks.get("a").id == w.mail.get("a").id and w.records.get("a").id == w.mail.get("a").id and w.records.get("a").open == 9)
    .then(rests).expect(w.broken == Set() and settle(w).mail.get("a").st == "missing")
  // A look finds nothing, and one after it an older mark, both at servers that are behind. The mark that stands still ends only
  // after the report.
  run foundMarkWaitsForTheReportTest = from({ ...asleep, records: asleep.records.setBy("a", r => { ...rest(r), st: "running" }), sleeping: Set("b") })
    .then(asks("P", "mark")).then(whole(lookAtMark(w, "P", NO_MARK), "P")).then(asks("P", "mark"))
    .then(whole(lookAtMark(w, "P", { ...w.marks.get("a"), id: 8, rev: 0 }), "P")).then(asks("P", "mark"))
    .expect(kept(w, "a") and w.records.get("a").mustReport)
    .then(reportsTo("P")).then(asks("P", "mark"))
    .expect(w.marks.get("a").st == "ended")
    .then(rests).expect(w.broken == Set())
  // A look at a server that is behind has P open a second mark. Before P writes it, an operator ends the one in force, fan-out
  // removes its answer, and the store is lost. P's mark then lands in the next store, so answers to three marks are left.
  run answersToThreeMarksGoTest = from(asleep).then(do(forward(lookAtMark(w, "P", NO_MARK), "P", 1)))
    .then(whole(operatorEnds(w, "a"), "O")).then(looks("F")).expect(w.mail.get("a").st == "missing" and w.roles.get("a").st == "none")
    .then(loses("marks")).then(do({ ...w, isDeaf: true })).then(rests)
    .expect(w.broken == Set())
  // A call from before the restore suspends the agent once more. The owner's own end of its last mark is written, and an answer to it is left.
  action sleepsAgain: bool = do({ ...w, sleeping: w.sleeping.union(Set("a")) })
  run answerOutlivesAnotherStartTest = from(asleep).then(resumesFrom("P")).then(sleepsAgain).then(do(compareAgent(w, "P")))
    .expect(w.records.get("a").st == "starting" and w.mail.get("a").st == "none")
    .then(do(startAgent(w, "P"))).then(whole(signIn(w, "a"), "sign")).then(do(seeAgent(w, "P")))
    .expect(w.records.get("a").st == "running" and not(isAtRest(w.records.get("a"))))
    .then(rests).expect(w.broken == Set() and settle(w).mail.get("a").st == "missing")
  // The store has taken the owner's own end, and P stops before it notes that. Then the agent sleeps again, and gets a mark.
  run ownEndThatNobodyHasNotedTest = from(asleep).then(do(wake(w, "a"))).then(do(startAgent(w, "P"))).then(whole(signIn(w, "a"), "sign"))
    .then(do(seeAgent(w, "P"))).then(do(forward(ownerLook(w, "P", "mark"), "P", 2))).then(do(stop(w, "P"))).then(sleepsAgain)
    .then(do(compareAgent(w, "Q"))).then(asks("Q", "mark"))
    .expect(kept(w, "a") and w.records.get("a").st == "starting")
    .then(claims).then(rests).expect(w.broken == Set())
  // P has named the only mark of a suspend that Q gives up. No process writes that mark once the agent sleeps after all.
  run givenUpMarkIsNotWrittenAgainTest = from(ready).then(do(suspend(w, "P"))).then(do(forward(lookAtMark(w, "P", NO_MARK), "P", 1)))
    .then(gives("Q")).then(sleepsAgain).then(do(compareAgent(w, "Q"))).then(asks("Q", "mark"))
    .expect(kept(w, "a") and w.marks.get("a").id == 2)
    .then(do(through(w, "P"))).expect(w.marks.get("a").id == 2)
    .then(rests).expect(w.broken == Set())
  // A start has had no effect, and mail waits.
  run startWithoutEffectTest = from(asleep).then(mails).then(answers("F")).then(asks("P", "mail")).then(do(startAgent(w, "P"))).then(sleepsAgain)
    .expect(w.records.get("a").st == "started" and frozen(w, "a"))
    .then(rests).expect(w.broken == Set() and not(frozen(settle(w), "a")))
  // The agent has reported back after a start, and sleeps again before its owner hears of that.
  run reportFromBeforeTheStartTest = from(asleep).then(asks("P", "mail")).then(do(setRecord(w, "a", { ...w.records.get("a"), st: "starting" })))
    .then(do(startAgent(w, "P"))).then(whole(signIn(w, "a"), "sign")).then(sleepsAgain).then(do(seeAgent(w, "P")))
    .then(do(compareAgent(w, "P"))).then(do(startAgent(w, "P"))).then(do(seeAgent(w, "P")))
    .expect(w.records.get("a").st == "started" and kept(w, "a"))
    .then(rests).expect(w.broken == Set())
  // The suspend of a restored record goes on to its end, on the answers to its mark. Then the call from before it takes effect.
  run delayedSuspendThatTheRecordExplainsTest = from(asleep).then(do(restoreRecord(w, "a", "suspending", true)))
    .then(asks("P", "mail")).then(asks("P", "roles"))
    .expect(w.records.get("a").st == "suspended")
    .then(do(doze(w, "a"))).then(rests)
    .expect(w.broken == Set() and w.records.get("a").st == "suspended" and frozen(w, "a"))
  // A suspend that begins with a whole record after a restore has no exception.
  run suspendAfterARestoreTest = from(asleep).then(comesBack("running")).then(rests).then(do(suspend(settle(w), "P")))
    .expect(w.records.get("a").st == "suspending" and w.restored == Set())
    .then(rests).expect(w.broken == Set() and settle(w).records.get("a").st == "suspended")

  // After a loss P has written the mark again and not noted it yet, and the operator ends it. Q finds that end beside the
  // record of the mark before.
  run lateMarkOverAnotherEndTest = from({ ...asleep, isDeaf: true }).then(loses("marks")).then(learns("P")).then(learns("Q"))
    .then(do(forward(lookAtMark(w, "P", w.marks.get("a")), "P", 2)))
    .then(whole(operatorEnds(w, "a"), "O"))
    .then(asks("Q", "mark"))
    .expect(w.records.get("a").isEnded and w.records.get("a").st == "starting")
    .then(do(through(w, "P"))).then(asks("P", "mark"))
    .then(do(startAgent(w, "P"))).then(whole(signIn(w, "a"), "sign")).then(do(seeAgent(w, "P")))
    .expect(isOwed(w.records.get("a")))
    .then(asks("P", "mark"))
    .expect(isOwedNothing(w.records.get("a")) and w.marks.get("a").st == "ended" and not(w.marks.get("a").stays))
    .then(rests)
    .expect(w.broken == Set())

  // ---- An answer goes only by the end of its own mark. In each order the servers lose the mark of an agent that sleeps, no
  // process of its owner runs any more, and mail comes.
  def isHeard: bool = w.mail.get("a").st == "waits" and wakesWithoutItsOwner and answerStays
  action mailComes = goesDown.then(mails).then(looks("F"))
  run answerStaysOverAnEmptyKeyTest = from(ready).then(freezes("P")).then(do(loseQuietly(w, "a"))).then(answers("F"))
    .expect(w.marks.get("a").st == "missing" and w.mail.get("a").st == "none")
    .then(mailComes).expect(isHeard).then(rests).expect(w.broken == Set())
  run answerStaysOverAnOlderEndTest = from(alone).then(do(loseQuietly(w, "a"))).then(answers("F"))
    .expect(w.marks.get("a").st == "ended" and w.mail.get("a").st == "none")
    .then(mailComes).expect(isHeard).then(rests).expect(w.broken == Set())

  run answerStaysBesideAnOlderMarkTest = sleepsBesideALateEnd.then(answers("F"))
    .expect(w.marks.get("a").st == "stands" and w.marks.get("a").id != w.mail.get("a").id)
    .then(steps("P", 1)).then(answers("F"))
    .expect(w.marks.get("a").st == "ended" and w.mail.get("a").st == "none")
    .then(mailComes).expect(isHeard)

  // P has opened A and has not written it. Q has given it up, and the agent sleeps under C. The servers lose both
  // entries of Q, other sessions use their numbers, and P writes A.
  action sleepsBesideALateMark = from(ready).then(do(suspend(w, "P"))).then(do(forward(ownerLook(w, "P", "mark"), "P", 1))).then(gives("Q"))
    .then(asks("Q", "mark")).then(settles("Q")).then(freezes("Q"))
  run answerStaysBesideALateMarkTest = sleepsBesideALateMark.then(do(loseTwice(w)))
    .then(do(suspend(w, "S"))).then(asks("S", "mark")).then(gives("S")).then(asks("S", "mark")).then(steps("P", 1)).then(answers("F"))
    .expect(w.marks.get("a").st == "stands" and w.marks.get("a").rev > 3 and w.marks.get("a").id != w.mail.get("a").id)
    .then(mailComes).expect(isHeard)
  // The same in a store that was made again while P's connection stayed up.
  pure def outlives(x: World, p: str): World = { ...x, knows: x.knows.set(p, x.ids.get("marks")), ops: x.ops.set(p, { ...x.ops.get(p), n: x.ids.get("marks") }) }
  run answerStaysInAStoreMadeAgainTest = sleepsBesideALateMark.then(loses("marks")).then(do(outlives(w, "P"))).then(steps("P", 1)).then(answers("F"))
    .expect(w.marks.get("a").st == "stands" and w.marks.get("a").id != w.mail.get("a").id)
    .then(mailComes).expect(isHeard)

  // The new store refuses the mark twice, since it holds a value there that nobody can read. `complete` does not wait for
  // that agent, and no machine has room for it.
  run answerStaysWithoutAMarkTest = from(asleep).then(loses("marks")).then(do({ ...w, room: false, marks: w.marks.set("a", { ...NO_MARK, rev: 9 }) }))
    .then(learns("P")).then(whole(lookAtMark(w, "P", NO_MARK), "P")).then(closes("P"))
    .expect(w.records.get("a").st == "starting" and w.complete.get("a").store == w.ids.get("marks"))
    .then(answers("F")).then(mailComes).expect(isHeard)

  // ---- The owner clears what is left. The servers lose the mark, its owner writes it again, and both answers name the
  // first one. Then the end of that one has to follow the end of the second.
  run repairedMarkLeavesNoAnswerTest = from(alone).then(do(loseQuietly(w, "a"))).then(asks("P", "mark")).then(resumes("P")).then(answers("F"))
    .expect(isOwedNothing(w.records.get("a")) and not(isAtRest(w.records.get("a"))) and w.mail.get("a").st == "none")
    .then(asks("P", "mark")).then(settles("P")).then(clears("P"))
    .expect(isAtRest(w.records.get("a")) and w.mail.get("a").st == "missing" and w.roles.get("a").st == "missing")
  // The end goes by its age before any service reads it.
  run unreadEndIsWrittenAgainTest = from(asleep).then(mails).then(looks("F")).then(asks("P", "mail")).then(resumes("P")).then(do(expireEnd(w, "a"))).then(answers("F"))
    .expect(w.mail.get("a").st == "waits")
    .then(asks("P", "mark")).then(settles("P")).then(clears("P"))
    .expect(isAtRest(w.records.get("a")) and w.mail.get("a").st == "missing" and w.roles.get("a").st == "missing")
  // The record comes back from before the suspend, and the agent runs again. The answers are newer, and name a mark that the
  // record does not know, so its end waits for a report.
  run noSuspendBesideAnAnswerTest = from(asleep).then(do({ ...forgotten(w), marks: w.marks.set("a", NO_MARK) }))
    .then(do(suspend(w, "P"))).then(asks("P", "mark"))
    .expect(w.records.get("a").st == "running" and w.records.get("a").mustReport and w.marks.get("a").st == "missing")
    .then(reportsTo("P")).then(asks("P", "mark")).then(clears("P")).then(marks("P"))
    .expect(w.records.get("a").st == "suspending" and w.marks.get("a").st == "stands")

  // The first mark of a suspend lands, both services answer it, and nobody notes that it stands. The store is lost, and a
  // look at the mark brings no answer. An old answer can still freeze the agent, so `complete` has to wait.
  run completeWaitsForAFirstMarkTest = from(ready).then(do(suspend(w, "P"))).then(do(drop(forward(ownerLook(w, "P", "mark"), "P", 2), "P"))).then(answers("F"))
    .then(loses("marks")).then(learns("Q")).then(closes("Q"))
    .expect(w.complete.get("a").store != w.ids.get("marks"))
    .then(hearsBoth("Q")).then(claims)
    .expect(w.records.get("a").st == "suspended" and markedKeepsRole)

  // P has found neither answer two times, and is about to save that none is left. A late answer lands, and Q alone hears of it.
  run answerThatTheOtherProcessHearsTest = from(asleep).then(resumesFrom("P")).then(answers("F")).then(asks("P", "mark"))
    .then(do(forward(ownerLook(w, "P", "mark"), "P", 1))).expect(w.ops.get("P").verdict == "rest")
    .then(do(answerLate(w, 1))).then(asks("Q", "mail")).then(do(through(w, "P"))).expect(not(isAtRest(w.records.get("a"))))
    .then(rests).expect(w.broken == Set() and settle(w).mail.get("a").st == "missing")
  // The same, and P saves first.
  run answerAfterTheRecordIsAtRestTest = from(asleep).then(resumesFrom("P")).then(clears("P")).expect(isAtRest(w.records.get("a")))
    .then(do(answerLate(w, 1))).then(asks("Q", "mail")).expect(not(isAtRest(w.records.get("a")))).then(rests).expect(w.broken == Set())

  // Nobody can decode the mark of an agent that sleeps. It keeps its role, both services say that mail waits, and its owner writes its
  // mark again.
  run damagedMarkKeepsItsAgentTest = from(asleep).then(do(damage(w, "a"))).then(claims).expect(markedKeepsRole and w.lease.get("a").held)
    .then(answers("F")).expect(w.mail.get("a").st == "waits" and w.roles.get("a").st == "waits")
    .then(asks("P", "mark")).expect(w.records.get("a").st == "starting" and w.marks.get("a").st == "stands").then(rests).expect(w.broken == Set())
  // No process of its owner runs, and mail comes.
  run damagedMarkHearsMailWithoutItsOwnerTest = from(asleep).then(goesDown).then(do(damage(w, "a"))).then(mails).then(rests).expect(w.broken == Set())
  // P is about to end the mark of an agent that runs. The value becomes one that nobody can decode, so the store refuses that end, and
  // the next one waits for a report: the agent could sleep under it.
  run markIsDamagedBeforeItsEndLandsTest = from(asleep).then(do(wake(w, "a"))).then(do(startAgent(w, "P"))).then(whole(signIn(w, "a"), "sign"))
    .then(do(seeAgent(w, "P"))).then(do(forward(ownerLook(w, "P", "mark"), "P", 1))).then(do(damage(w, "a"))).then(do(through(w, "P")))
    .expect(w.marks.get("a").st == "damaged" and isOwed(w.records.get("a")))
    .then(asks("P", "mark")).expect(w.records.get("a").mustReport).then(asks("Q", "mark")).expect(w.marks.get("a").st == "damaged" and foundEndsAfterAReport)
    .then(reportsTo("Q")).then(asks("Q", "mark")).expect(w.marks.get("a").st == "ended" and foundEndsAfterAReport).then(rests).expect(w.broken == Set())
  // The record comes back from before the suspend of an agent that sleeps, and nobody can decode its mark.
  run damagedMarkOfAForgottenSuspendTest = from(asleep).then(do(damage(w, "a"))).then(do(restoreRecord(w, "a", "running", true))).then(asks("P", "mark"))
    .expect(w.records.get("a").mustReport and kept(w, "a")).then(do(doze(w, "a"))).then(asks("P", "mark")).expect(w.records.get("a").st == "starting" and kept(w, "a"))
    .then(rests).expect(w.broken == Set())

  // The record comes back from before the suspend, and fan-out has ended its mark. The agent sleeps, so a new mark goes over that end.
  // Once the agent works, its owner writes that end again after its own.
  run newMarkOwesTheEndUnderItTest = from(asleep).then(do(putEnded(w, "a", w.marks.get("a"), "session"))).then(do(restoreRecord(w, "a", "running", false)))
    .then(asks("P", "mark")).expect(w.marks.get("a").st == "ended").then(asks("P", "mark")).expect(w.marks.get("a").st == "stands" and w.marks.get("a").id != 1)
    .then(rests).expect(w.broken == Set())
  // The same while the agent works, and its owner suspends it. The suspend is given up, since that end comes first.
  run suspendGivesWayToTheEndOfAnotherMarkTest = from(asleep).then(do(forgotten(w))).then(do(putEnded(w, "a", w.marks.get("a"), "session")))
    .then(do(suspend(w, "P"))).expect(w.records.get("a").st == "suspending").then(asks("P", "mark"))
    .expect(w.records.get("a").st == "running" and w.marks.get("a").stays).then(asks("P", "mark")).expect(w.marks.get("a").id == 1 and not(w.marks.get("a").stays))
    .then(rests).expect(w.broken == Set())
  // The owner's end of its own mark is there, and an answer waits for it. Another end that it owes waits for that answer, and nothing is
  // written meanwhile.
  run takenEndStaysWhileAnAnswerWaitsTest = from({ ...asleep, sleeping: Set("b"), marks: asleep.marks.setBy("a", m => { ...m, st: "ended" }),
      records: asleep.records.setBy("a", r => { ...rest(r), st: "running", id: 1, isOver: true, drains: true, debts: Set(9) }) })
    .then(asks("P", "mark")).then(asks("P", "mark")).expect(w.marks.get("a").rev == asleep.marks.get("a").rev and w.records.get("a").isOver)
    .then(rests).expect(w.broken == Set() and isAtRest(settle(w).records.get("a")))

  // Fan-out has ended a mark that the record does not know. Its owner writes that end again, and its own one only then.
  run endBySomebodyElseIsWrittenAgainTest = from(asleep).then(do(forgotten(w))).then(do(putEnded(w, "a", w.marks.get("a"), "session")))
    .expect(w.marks.get("a").stays).then(asks("P", "mark")).then(asks("P", "mark")).expect(not(w.marks.get("a").stays) and w.marks.get("a").id == 1).then(rests).expect(w.broken == Set())
}
