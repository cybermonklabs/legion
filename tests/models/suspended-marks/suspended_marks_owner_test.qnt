// -*- mode: Bluespec; -*-
/// Scripted orders of events of the owner and of a soft claim. Each run is the order that one planted fault needs: the
/// rule refuses it here, and the patch in faults/ that manifest.json names with the run lets it
/// through and breaks the property that the run ends on.
module suspended_marks_owner_test {
  import suspended_marks.* from "./suspended_marks"
  import suspended_marks_acts.* from "./suspended_marks_acts"

  // "Nothing waits" for the first mark still lies there when the second mark is set.
  run answerWithoutTheIdTest = from(ready).then(marks("P")).then(answers("F"))
    .then(gives("P")).then(asks("P", "mark")).then(clears("P")).then(mails).then(marks("P")).then(hearsBehind("P", "mail")).then(hearsBehind("P", "roles"))
    .expect(frozenMissedNothing)

  // P is about to end the first mark. Its successor Q has ended it, set a second one and frozen the agent.
  run endWithoutItsConditionTest = from(late).then(steps("P", 1)).then(asks("Q", "mark"))
    .then(clears("Q")).then(freezes("Q")).then(steps("P", 1)).then(claims)
    .expect(markedKeepsRole)
  run endJudgedBeforeTheKeyTest = from(late).then(asks("Q", "mark"))
    .then(clears("Q")).then(freezes("Q")).then(steps("P", 2)).then(claims)
    .expect(markedKeepsRole)

  // The servers lose the first mark without a word, while P is about to end it. The end stays owed, so no suspend begins
  // before the store has taken an end, and P's late one hits no mark of the next suspend.
  run newMarkSurvivesAQuietLossTest = from(late).then(steps("P", 1)).then(do(loseQuietly(w, "a"))).then(asks("Q", "mark")).then(asks("Q", "mark")).then(freezes("Q"))
    .expect(w.quiet == Set() and kept(w, "a"))
    .then(steps("P", 1)).then(claims)
    .expect(markedKeepsRole and kept(w, "a"))

  // The servers lose the end too that Q wrote, so Q's next mark gets the number on which P read the first one. P's late end
  // takes it away, which the design accepts until Q's next pass. The mark after it counts as any other.
  run endAfterTwoQuietLossesTest = from(late).then(steps("P", 1)).then(do(loseQuietly(w, "a"))).then(asks("Q", "mark")).then(do(loseQuietly(w, "a")))
    .then(asks("Q", "mark")).then(freezes("Q"))
    .expect(w.quiet == Set() and kept(w, "a"))
    .then(steps("P", 1))
    .expect(not(kept(w, "a")))
    .then(claims)
    .expect(markedKeepsRole)
    .then(asks("Q", "mark"))
    .expect(w.quiet == Set() and kept(w, "a"))

  // Q finds nothing at a server that is behind. The store refuses its end, so no suspend begins until one has landed.
  run noSuspendWhileAnEndIsOwedTest = from(late).then(steps("P", 1)).then(whole(lookAtMark(w, "Q", NO_MARK), "Q")).then(do(suspend(w, "Q")))
    .expect(isOwed(w.records.get("a")) and kept(w, "a"))
    .then(steps("P", 1)).then(asks("Q", "mark"))
    .expect(isOwedNothing(w.records.get("a")) and not(kept(w, "a")))

  // P has heard "nothing waits" from both. Before it freezes the agent, Q gives the suspend up and ends the mark.
  run freezeByAnOldProcessTest = from(marked).then(answers("F")).then(asks("P", "mail")).then(do(ownerLook(w, "P", "roles")))
    .then(gives("Q")).then(asks("Q", "mark")).then(steps("P", 1)).then(claims)
    .expect(markedKeepsRole)

  // Between the claim's two reads the owner puts its mark and `complete` into the new store.
  run markReadBeforeCompleteTest = from(asleep).then(loses("marks")).then(do(claim(w, "a")))
    .then(steps("claim", 1)).then(recovers("P")).then(steps("claim", 3))
    .expect(markedKeepsRole)

  // The claim begins while the agent sleeps. The agent wakes and works again before the claim goes on.
  run silenceReadBeforeTheMarkTest = from(asleep).then(mails).then(looks("F")).then(asks("P", "mail"))
    .then(do(claim(w, "a"))).then(steps("claim", 1))
    .then(do(startAgent(w, "P"))).then(whole(signIn(w, "a"), "sign")).then(do(seeAgent(w, "P"))).then(asks("P", "mark"))
    .then(steps("claim", 3))
    .expect(workingKeepsRole)

  // A process comes to `complete` before the mark of its agent is written again, as after a look that nobody answered.
  run completeBeforeTheMarksTest = from(asleep).then(loses("marks")).then(learns("P")).then(closes("P")).then(claims)
    .expect(markedKeepsRole)

  // P has found that its agent works, and pauses. Q suspends the agent, and then the store of marks is lost.
  run recordReadBeforeTheStoreTest = from(ready).then(loses("marks")).then(learns("P")).then(do(completes(w, "P"))).then(steps("P", 1))
    .then(learns("Q")).then(freezes("Q")).then(loses("marks")).then(steps("P", 1)).then(claims)
    .expect(markedKeepsRole)

  // P read the store's identity before the loss, and the key after it. Q has put everything right and has suspended the
  // agent again.
  run storeIsNotAskedAgainTest = from(ready).then(loses("marks")).then(learns("Q")).then(closes("Q")).then(freezes("Q"))
    .expect(w.knows.get("P") != w.ids.get("marks"))
    .then(asks("P", "mark"))
    .expect(startsForCause)

  // The servers lose the mark without a word. Under it lies nothing, or the end of an earlier mark.
  run ownerOnlyHearsItsReaderTest = from(ready).then(freezes("P")).then(do(loseQuietly(w, "a"))).then(rests)
    .expect(markedKeepsRole)
  run olderEndIsLeftTest = from(ready).then(marks("P")).then(gives("P")).then(asks("P", "mark")).then(asks("P", "mark")).then(freezes("P"))
    .then(do(loseQuietly(w, "a")))
    .expect(w.marks.get("a").st == "ended" and w.records.get("a").st == "suspended")
    .then(rests)
    .expect(markedKeepsRole)

  // The operator ends the mark. Its owner sees that and starts the agent, and then the store of marks is lost.
  run endSeenBeforeALossTest = from(asleep).then(whole(operatorEnds(w, "a"), "O")).then(asks("P", "mark"))
    .then(loses("marks")).then(learns("P")).then(asks("P", "mark"))
    .expect(endHolds)

  // Mail woke the owner, and the agent that it started has not signed in yet.
  run endBeforeTheAgentHasSignedInTest = from(asleep).then(mails).then(looks("F")).then(asks("P", "mail"))
    .then(do(startAgent(w, "P"))).then(asks("P", "mark")).then(claims)
    .expect(markedKeepsRole)

  // The operator ends the mark while its owner is away, for longer than an end of the owner itself lasts.
  run operatorsEndOutlastsTheOwnerTest = from(asleep).then(whole(operatorEnds(w, "a"), "O")).then(do(expireEnd(w, "a"))).then(asks("P", "mark"))
    .expect(endHolds and w.records.get("a").st == "starting" and w.marks.get("a").st == "ended")

  // P writes a lost mark again and stops before it notes that. The operator ends that mark.
  run repairEndedBeforeItIsNotedTest = from(asleep).then(loses("marks")).then(learns("P")).then(do(forward(ownerLook(w, "P", "mark"), "P", 2))).then(do(drop(w, "P")))
    .expect(w.records.get("a").st == "suspended" and w.marks.get("a").st == "stands" and names(w.records.get("a"), w.marks.get("a").id))
    .then(whole(operatorEnds(w, "a"), "O")).then(asks("P", "mark"))
    .expect(endHolds and w.records.get("a").st == "starting" and w.marks.get("a").st == "ended")
  run repairOfAStartingAgentEndedTest = from(asleep).then(mails).then(looks("F")).then(asks("P", "mail")).then(loses("marks")).then(learns("P"))
    .then(do(forward(ownerLook(w, "P", "mark"), "P", 2))).then(do(drop(w, "P")))
    .expect(names(w.records.get("a"), w.marks.get("a").id))
    .then(whole(operatorEnds(w, "a"), "O")).then(asks("P", "mark"))
    .expect(endHolds and w.records.get("a").st == "starting" and w.marks.get("a").st == "ended")

  // Q finds nothing at a server that is behind and is about to write a second mark. The operator ends the one in force.
  run endOfTheMarkInForceBesideAnOpenOneTest = from(asleep).then(do(forward(lookAtMark(w, "Q", NO_MARK), "Q", 1)))
    .expect(names(w.records.get("a"), w.marks.get("a").id))
    .then(whole(operatorEnds(w, "a"), "O")).then(do(through(w, "Q"))).then(asks("P", "mark"))
    .expect(endHolds and w.records.get("a").st == "starting" and w.marks.get("a").st == "ended")
  // The same look, and nobody ends anything: the agent sleeps on under its mark.
  run openMarkWakesNobodyTest = from(asleep).then(do(forward(lookAtMark(w, "Q", NO_MARK), "Q", 1))).then(do(drop(w, "Q"))).then(asks("P", "mark")).then(hearsBoth("P"))
    .expect(w.records.get("a").st == "suspended" and kept(w, "a"))
    .then(rests)
    .expect(w.broken == Set())

  // The only mark of a suspend lands and is answered, and P stops before it notes that. The servers lose the mark without a
  // word, and mail comes.
  run oldAnswersFreezeNobodyTest = from(ready).then(do(suspend(w, "P"))).then(do(forward(ownerLook(w, "P", "mark"), "P", 2))).then(do(drop(w, "P"))).then(answers("F"))
    .expect(w.marks.get("a").st == "stands" and w.records.get("a").st == "suspending" and w.mail.get("a").st == "none" and w.roles.get("a").st == "none")
    .then(do(loseQuietly(w, "a"))).then(mails).then(learns("Q")).then(asks("Q", "mark")).then(hearsBoth("Q"))
    .expect(frozenMissedNothing)
    .then(rests)
    .expect(w.broken == Set())
  // The servers lose the mark between its two answers, and mail comes. The next pass starts the agent.
  pure def loseAMarkBetweenItsAnswers(x: World): World = loseQuietly(through(ownerLook(x, "P", "mail"), "P"), "a")
  run markLostBetweenItsAnswersTest = from(marked).then(answers("F")).then(do(loseAMarkBetweenItsAnswers(w))).then(do(publish(w, "a"))).then(asks("P", "roles"))
    .expect(w.records.get("a").st == "suspended" and w.marks.get("a").st == "missing" and frozenMissedNothing)
    .then(asks("P", "mark"))
    .expect(w.records.get("a").st == "starting")
    .then(rests)
    .expect(w.broken == Set())
  // The same, and the mail is copied before the agent freezes.
  run mailCopiedBeforeTheFreezeUnderALostMarkTest = from(marked).then(answers("F")).then(do(loseAMarkBetweenItsAnswers(w))).then(mails).then(asks("P", "roles"))
    .expect(w.records.get("a").st == "suspended" and w.marks.get("a").st == "missing" and frozenMissedNothing)
    .then(asks("P", "mark"))
    .expect(w.records.get("a").st == "starting")
    .then(rests)
    .expect(w.broken == Set())

  // The same two, and another process gives the suspend up before the agent freezes.
  run suspendGivenUpBeforeTheFreezeTest = from(marked).then(answers("F")).then(do(loseAMarkBetweenItsAnswers(w))).then(do(publish(w, "a")))
    .then(do(ownerLook(w, "P", "roles"))).then(asks("Q", "mark")).then(steps("P", 1))
    .expect(isOwed(w.records.get("a")))
    .then(rests)
    .expect(w.broken == Set())
  run suspendGivenUpBeforeTheFreezeUnderCopiedMailTest = from(marked).then(answers("F")).then(do(loseAMarkBetweenItsAnswers(w))).then(mails)
    .then(do(ownerLook(w, "P", "roles"))).then(asks("Q", "mark")).then(steps("P", 1))
    .expect(isOwed(w.records.get("a")))
    .then(rests)
    .expect(w.broken == Set())

  // P pauses before the only write of a mark, and Q gives the suspend up. The mark lands before Q's end does.
  run onlyWriteBeforeTheEndTest = from(ready).then(do(suspend(w, "P"))).then(do(forward(ownerLook(w, "P", "mark"), "P", 1))).then(whole(lookAtMark(w, "Q", NO_MARK), "Q"))
    .expect(isOwed(w.records.get("a")))
    .then(do(forward(lookAtMark(w, "Q", NO_MARK), "Q", 1))).then(do(through(w, "P"))).then(do(through(w, "Q")))
    .expect(kept(w, "a") and isOwed(w.records.get("a")))
    .then(asks("Q", "mark"))
    .expect(not(kept(w, "a")) and isOwedNothing(w.records.get("a")))
    .then(rests)
    .expect(w.broken == Set())
  // The same, and the mark comes after Q's end. The next suspend works.
  run onlyWriteAfterTheEndTest = from(ready).then(do(suspend(w, "P"))).then(do(forward(ownerLook(w, "P", "mark"), "P", 1)))
    .then(whole(lookAtMark(w, "Q", NO_MARK), "Q")).then(do(suspend(w, "Q")))
    .expect(isOwed(w.records.get("a")))
    .then(whole(lookAtMark(w, "Q", NO_MARK), "Q"))
    .expect(isOwedNothing(w.records.get("a")))
    .then(do(through(w, "P")))
    .expect(not(kept(w, "a")) and isOwedNothing(w.records.get("a")))
    .then(learns("Q")).then(asks("Q", "mark")).then(freezes("Q"))
    .expect(w.records.get("a").st == "suspended" and kept(w, "a"))
    .then(rests)
    .expect(w.broken == Set())

  // The servers lose the mark while its agent starts, and no machine lets the agent sign in.
  run startingAgentIsNotMarkedAgainTest = from(alone).then(mails).then(looks("F")).then(asks("P", "mail"))
    .then(do(startAgent(w, "P"))).then(do(loseQuietly(w, "a"))).then(rests)
    .expect(markedKeepsRole)

  // No server can read a value in front of the mark, so the owner's reader does not bring it. The agent has
  // reported back.
  run owedEndIsDroppedTest = from({ ...asleep, isDeaf: true }).then(mails).then(looks("F")).then(asks("P", "mail"))
    .then(do(startAgent(w, "P"))).then(whole(signIn(w, "a"), "sign")).then(do(seeAgent(w, "P")))
    .expect(isOwed(w.records.get("a")) and kept(w, "a"))
    .then(rests)
    .expect(endNotRefusedForGood)

  // The owner gives a suspend up and asks for the next one before it has ended the mark of the first, then gives that
  // one up too.
  run suspendForgetsAnOwedEndTest = from({ ...ready, isDeaf: true }).then(marks("P")).then(gives("P"))
    .then(do(suspend(w, "P")))
    .expect(isOwed(w.records.get("a")) and kept(w, "a"))
    .then(rests)
    .expect(endNotRefusedForGood)

  // The server that answers P cannot read the mark that stands, and the owner's reader brings nothing.
  run emptyLookEndsNothingTest = from({ ...asleep, isDeaf: true }).then(mails).then(looks("F")).then(asks("P", "mail"))
    .then(do(startAgent(w, "P"))).then(whole(signIn(w, "a"), "sign")).then(do(seeAgent(w, "P")))
    .expect(isOwed(w.records.get("a")) and kept(w, "a"))
    .then(whole(lookAtMark(w, "P", NO_MARK), "P"))
    .expect(endNotRefusedForGood and isOwed(w.records.get("a")))
    .then(asks("P", "mark"))
    .expect(isOwedNothing(w.records.get("a")) and not(kept(w, "a")))

  // Q pauses before the first mark of a suspend. P gives the suspend up and finds an empty key.
  run lateFirstMarkTest = from({ ...ready, isDeaf: true }).then(do(suspend(w, "P"))).then(do(forward(lookAtMark(w, "Q", NO_MARK), "Q", 1)))
    .then(gives("P")).then(whole(lookAtMark(w, "P", NO_MARK), "P"))
    .expect(isOwedNothing(w.records.get("a")))
    .then(do(through(w, "Q")))
    .expect(endNotRefusedForGood and not(kept(w, "a")))

  // The same, and the end that P wrote goes by its age before Q goes on.
  run lateFirstMarkAfterTheEndIsGoneTest = from({ ...ready, isDeaf: true }).then(do(suspend(w, "P"))).then(do(forward(lookAtMark(w, "Q", NO_MARK), "Q", 1)))
    .then(gives("P")).then(whole(lookAtMark(w, "P", NO_MARK), "P")).then(do(expireEnd(w, "a")))
    .then(do(through(w, "Q")))
    .expect(endNotRefusedForGood and not(kept(w, "a")))

  // The same, and Q goes on after a loss. Its mark names no number, so the new store takes it. It ends after the next report
  // of the agent, which runs.
  run lateFirstMarkInTheNextStoreTest = from(ready).then(do(suspend(w, "P"))).then(do(forward(lookAtMark(w, "Q", NO_MARK), "Q", 1)))
    .then(gives("P")).then(whole(lookAtMark(w, "P", NO_MARK), "P")).then(loses("marks")).then(learns("P")).then(asks("P", "mark"))
    .then(closes("P"))
    .expect(isAtRest(w.records.get("a")) and not(kept(w, "a")))
    .then(do(through(w, "Q")))
    .expect(kept(w, "a"))
    .then(asks("P", "mark"))
    .expect(kept(w, "a") and w.records.get("a").mustReport)
    .then(do(seeAgent(w, "P"))).expect(w.records.get("a").mustReport)
    .then(reportsTo("P")).then(asks("P", "mark"))
    .expect(w.broken == Set() and w.marks.get("a").st == "ended" and w.signed.get("a") == 1)
  // A server that is behind shows P a mark that has ended. No mark goes up again.
  run staleLookBringsNoMarkTest = from(asleep).then(resumesFrom("P")).then(clears("P"))
    .expect(isAtRest(w.records.get("a")))
    .then(whole(lookAtMark(w, "P", asleep.marks.get("a")), "P")).then(asks("P", "mark"))
    .expect(w.records.get("a").mustReport and w.marks.get("a").st == "ended")
    .then(rests).expect(w.broken == Set() and w.marks.get("a").st == "ended")

  // ---- The owner's records come back from a backup, and the agent sleeps.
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
    .then(do(start(w, "P"))).then(learns("P")).then(asks("P", "mark")).then(asks("P", "mark"))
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
    .then(asks("P", "mark"))
    .expect(w.marks.get("a").st == "ended" and w.records.get("a").isOver and w.records.get("a").found == 0)
    .then(rests).expect(w.broken == Set())
  // The mark that stands is one of an earlier record. Its end leaves that of the record's own mark owed.
  run endOfAnotherMarkLeavesTheOwedOneTest = from({ ...asleep, records: asleep.records.setBy("a", r => { ...rest(r), st: "running", id: 9, drains: true }), sleeping: Set("b") })
    .then(asks("P", "mark")).expect(w.records.get("a").found > 0 and kept(w, "a"))
    .then(reportsTo("P")).then(asks("P", "mark"))
    .expect(w.marks.get("a").st == "ended" and w.records.get("a").id == 9 and not(w.records.get("a").isOver) and w.records.get("a").found == 0)
    .then(rests).expect(w.broken == Set())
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

  // P is about to end A. Q has ended it, and the agent sleeps under C. The servers lose both entries of Q, so A stands
  // again, and P's end of it lands.
  action sleepsBesideALateEnd = from(late).then(steps("P", 1)).then(asks("Q", "mark")).then(asks("Q", "mark")).then(freezes("Q")).then(do(loseTwice(w)))
  run answerStaysBesideAnOlderMarkTest = sleepsBesideALateEnd.then(answers("F"))
    .expect(w.marks.get("a").st == "stands" and w.marks.get("a").id != w.mail.get("a").id)
    .then(steps("P", 1)).then(answers("F"))
    .expect(w.marks.get("a").st == "ended" and w.mail.get("a").st == "none")
    .then(mailComes).expect(isHeard)

  // P has opened A and has not written it. Q has given it up, and the agent sleeps under C. The servers lose both
  // entries of Q, other sessions use their numbers, and P writes A.
  action sleepsBesideALateMark = from(ready).then(do(suspend(w, "P"))).then(do(forward(ownerLook(w, "P", "mark"), "P", 1))).then(gives("Q"))
    .then(asks("Q", "mark")).then(asks("Q", "mark")).then(freezes("Q"))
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
    .then(asks("P", "mark")).then(asks("P", "mark")).then(answers("F")).then(asks("P", "mark"))
    .expect(isAtRest(w.records.get("a")) and w.mail.get("a").st == "missing" and w.roles.get("a").st == "missing")
  // The end goes by its age before any service reads it.
  run unreadEndIsWrittenAgainTest = from(asleep).then(mails).then(looks("F")).then(asks("P", "mail")).then(resumes("P")).then(do(expireEnd(w, "a"))).then(answers("F"))
    .expect(w.mail.get("a").st == "waits")
    .then(asks("P", "mark")).then(asks("P", "mark")).then(answers("F")).then(asks("P", "mark"))
    .expect(isAtRest(w.records.get("a")) and w.mail.get("a").st == "missing" and w.roles.get("a").st == "missing")
  // The record comes back from before the suspend, and the agent runs again. The answers are newer.
  pure def forgotten(x: World): World = { ...x, sleeping: x.sleeping.exclude(Set("a")), records: x.records.set("a", ready.records.get("a")) }
  run noSuspendBesideAnAnswerTest = from(asleep).then(do({ ...forgotten(w), marks: w.marks.set("a", NO_MARK) }))
    .then(do(suspend(w, "P"))).then(asks("P", "mark"))
    .expect(w.records.get("a").st == "running" and w.marks.get("a").st == "missing")
    .then(asks("P", "mark")).then(answers("F")).then(asks("P", "mark")).then(marks("P"))
    .expect(w.records.get("a").st == "suspending" and w.marks.get("a").st == "stands")

  // The first mark of a suspend lands, both services answer it, and nobody notes that it stands. The store is lost, and a
  // look at the mark brings no answer. An old answer can still freeze the agent, so `complete` has to wait.
  run completeWaitsForAFirstMarkTest = from(ready).then(do(suspend(w, "P"))).then(do(drop(forward(ownerLook(w, "P", "mark"), "P", 2), "P"))).then(answers("F"))
    .then(loses("marks")).then(learns("Q")).then(closes("Q"))
    .expect(w.complete.get("a").store != w.ids.get("marks"))
    .then(hearsBoth("Q")).then(claims)
    .expect(w.records.get("a").st == "suspended" and markedKeepsRole)

  // ---- The operator. The servers show an older mark, and an end by an operator names that one. It still ends the suspend.
  run operatorEndsWhateverStandsTest = sleepsBesideALateEnd.then(whole(operatorEnds(w, "a"), "O")).then(asks("Q", "mark"))
    .expect(w.records.get("a").st == "starting" and w.marks.get("a").st == "ended")
    .then(resumes("Q"))
    .expect(not(kept(w, "a")) and w.marks.get("a").word == 0)
  run operatorEndsALostMarkTest = from(alone).then(do(loseTwice(w))).then(do({ ...w, marks: w.marks.set("a", NO_MARK) })).then(whole(operatorEnds(w, "a"), "O")).then(asks("P", "mark"))
    .expect(w.records.get("a").st == "starting" and not(kept(w, "a")))
  // The servers lose the owner's own end and the mark of the next suspend. The operator's end shows again, and is answered.
  run operatorsEndCountsOnceTest = from(ready).then(freezes("P")).then(whole(operatorEnds(w, "a"), "O")).then(asks("P", "mark")).then(resumes("P")).then(answers("F")).then(asks("P", "mark"))
    .expect(isAtRest(w.records.get("a")))
    .then(marks("P")).then(do(copy(w, "F"))).then(answers("F")).then(hearsBoth("P")).then(do(loseTwice(w)))
    .expect(w.marks.get("a").word > 0 and w.records.get("a").st == "suspended")
    .then(asks("P", "mark"))
    .expect(w.marks.get("a").st == "stands")
  run operatorsEndAtRestIsAnsweredTest = from(ready).then(whole(operatorEnds(w, "a"), "O")).then(asks("P", "mark"))
    .expect(w.marks.get("a").st == "ended" and w.marks.get("a").word == 0)
    .then(asks("P", "mark"))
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
    .then(asks("Q", "mark")).then(asks("Q", "mark")).then(freezes("Q"))
    .then(whole(lookAtMark(w, "Q", w.oldMarks.get("a").fold(NO_MARK, (last, m) => if (m.word > 0) m else last)), "Q"))
    .expect(w.records.get("a").st == "suspended" and w.marks.get("a").st == "stands")
  // The key shows the end of an earlier suspend, since the servers have lost the mark. The operator ends this one too.
  run operatorEndsBesideAnEarlierEndTest = from(ready).then(freezes("P")).then(do(wake(w, "a"))).then(resumes("P")).then(answers("F")).then(asks("P", "mark"))
    .then(marks("P")).then(do(copy(w, "F"))).then(answers("F")).then(hearsBoth("P")).then(do(loseQuietly(w, "a"))).then(goesDown)
    .expect(w.records.get("a").st == "suspended" and w.marks.get("a").st == "ended")
    .then(whole(operatorEnds(w, "a"), "O")).then(do(start(w, "P"))).then(learns("P")).then(asks("P", "mark"))
    .expect(w.records.get("a").st == "starting" and w.marks.get("a").st == "ended")
  // The operator runs his command twice before a service has read the first end.
  run operatorEndsTwiceTest = from(asleep).then(goesDown).then(whole(operatorEnds(w, "a"), "O")).then(whole(operatorEnds(w, "a"), "O"))
    .then(answers("F"))
    .expect(w.mail.get("a").st == "missing" and w.roles.get("a").st == "missing")
  // The record comes back from before the suspend, and the agent runs again. Its owner's end over the operator's still ends
  // the mark that the answers name.
  run operatorsEndKeepsItsMarkTest = from(asleep).then(do(forgotten(w)))
    .then(whole(operatorEnds(w, "a"), "O")).then(asks("P", "mark")).then(answers("F"))
    .expect(w.marks.get("a").word == 0 and w.mail.get("a").st == "missing" and w.roles.get("a").st == "missing")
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
  // Its agent's mark was set in a store that was lost, so `complete` could not name this one by itself.
  run ownerThatIsBackSaysSoAtOnceTest = from(asleep).then(loses("marks")).then(goesDown).then(whole(operatorCloses(w), "O"))
    .then(do(start(w, "P"))).then(learns("P")).then(closes("P"))
    .expect(not(w.complete.get("a").gone) and w.complete.get("a").store == w.ids.get("marks") and w.records.get("a").st == "suspended")
}
