// -*- mode: Bluespec; -*-
/// Scripted orders of events of the owner and of a soft claim. Each run is the order that one planted fault needs: the
/// rule refuses it here, and the patch in faults/ that manifest.json names with the run lets it
/// through and breaks the property that the run ends on.
module suspended_marks_owner_test {
  import suspended_marks.* from "./suspended_marks"
  import suspended_marks_acts.* from "./suspended_marks_acts"
  import suspended_marks_small as small from "./suspended_marks_small"

  // "Nothing waits" for the first mark still lies there when the second mark is set.
  run answerWithoutTheIdTest = from(ready).then(marks("P")).then(answers("F"))
    .then(gives("P")).then(asks("P", "mark")).then(clears("P")).then(mails).then(marks("P")).then(hearsBehind("P", "mail")).then(hearsBehind("P", "roles"))
    .expect(frozenMissedNothing)

  // P is about to end the first mark. Its successor Q has ended it, set a second one and frozen the agent.
  run endWithoutItsConditionTest = from(late).then(steps("P", 1)).then(asks("Q", "mark"))
    .then(clears("Q")).then(freezes("Q"))
    .expect(w.ops.get("P").verdict == "end" and w.records.get("a").st == "suspended" and w.marks.get("a").st == "stands")
    .then(steps("P", 1)).then(claims)
    .expect(markedKeepsRole)
  // The same state by the steps of the small instance alone. That holds no end of P, since the store would refuse it in any case.
  action asksInSmall(key: str): bool = small::becomes(advance(ownerLook(w, "P", key), "P"))
  action goesOnInSmall = small::becomes(advance(w, if (w.ops.get("P") == IDLE) "Q" else "P"))
  // What the owner's processes do gives them their names there, so an act tells which one is meant.
  action goesOnWith(verdict: str): bool = small::becomes(advance(w, if (w.ops.get("P").verdict == verdict) "P" else "Q"))
  action marksInSmall = small::becomes(suspend(w, "P")).then(asksInSmall("mark")).then(goesOnInSmall).then(goesOnInSmall)
  run frozenBesideAnOldEndInSmallTest = from(small::plain({ ...ready, scope: Set("a"), scene: "small" })).then(marksInSmall).then(small::becomes(giveUp(w, "P")))
    .then(asksInSmall("mark")).then(asksInSmall("mark")).then(goesOnInSmall).then(goesOnInSmall)
    .then(asksInSmall("mark")).then(asksInSmall("mark")).then(goesOnWith("rest"))
    .then(marksInSmall).then(small::becomes(through(look(lookAt(w, "F", Set("a")), "F", "a"), "F"))).then(small::becomes(through(judge(lookAt(w, "R", Set("a")), "a"), "judge")))
    .then(small::becomes(through(ownerLook(w, "P", "mail"), "P"))).then(small::becomes(through(ownerLook(w, "P", "roles"), "P")))
    .expect(w.ops.get("P") == IDLE and w.ops.get("Q") == IDLE and w.records.get("a").st == "suspended" and w.marks.get("a").st == "stands")
    .expect(small::holdsAtEachStep)
  // One process has seen the owner's end, and is about to save that the agent is at rest. The servers have lost that end, and fan-out answers the
  // mark that stands again. The other one ends it once more, that end goes by its age, and the first one saves. Only the owner's reader
  // leads to the answer then.
  run answerBesideTheSaveInSmallTest = from(small::plain({ ...ready, scope: Set("a"), scene: "small" })).then(marksInSmall).then(small::becomes(giveUp(w, "P")))
    .then(asksInSmall("mark")).then(goesOnInSmall).then(goesOnInSmall).then(asksInSmall("mark")).then(small::becomes(loseQuietly(w, "a")))
    .then(asksInSmall("mark")).then(small::becomes(advance(lookAtMark(w, "P", w.oldMarks.get("a").fold(NO_MARK, (last, m) => if (m.st == "ended") m else last)), "P")))
    .expect(Set("P", "Q").map(p => w.ops.get(p).verdict) == Set("end", "rest"))
    .then(small::becomes(through(look(lookAt(w, "F", Set("a")), "F", "a"), "F"))).then(goesOnWith("end")).then(small::becomes(expireEnd(w, "a")))
    .then(goesOnWith("rest"))
    .expect(isAtRest(w.records.get("a")) and w.marks.get("a").st == "missing" and w.mail.get("a").st == "none")
    .then(rests).expect(w.broken == Set())
  run endJudgedBeforeTheKeyTest = from(late).then(asks("Q", "mark"))
    .then(clears("Q")).then(freezes("Q")).then(steps("P", 2)).then(claims)
    .expect(markedKeepsRole)

  // The servers lose the first mark without a word, while P is about to end it. The end stays owed, so no suspend begins
  // before the store has taken an end, and P's late one hits no mark of the next suspend.
  run newMarkSurvivesAQuietLossTest = from(late).then(steps("P", 1)).then(do(loseQuietly(w, "a"))).then(asks("Q", "mark")).then(settles("Q")).then(freezes("Q"))
    .expect(w.quiet == Set() and kept(w, "a"))
    .then(steps("P", 1)).then(claims)
    .expect(markedKeepsRole and kept(w, "a"))

  // The servers lose the end too that Q wrote, so Q's next mark gets the number on which P read the first one. P's late end
  // takes it away, which the design accepts until Q's next pass. The mark after it counts as any other.
  run endAfterTwoQuietLossesTest = from(late).then(steps("P", 1)).then(do(loseQuietly(w, "a"))).then(asks("Q", "mark")).then(do(loseQuietly(w, "a")))
    .then(settles("Q")).then(freezes("Q"))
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
  run olderEndIsLeftTest = from(ready).then(marks("P")).then(gives("P")).then(asks("P", "mark")).then(settles("P")).then(freezes("P"))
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
    .expect(endHolds)
    .expect(w.records.get("a").st == "starting" and w.marks.get("a").st == "ended")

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

  // The store is lost, and both processes are about to write the same mark again. One of them finds the key taken.
  run bothWriteOneRepairTest = from(asleep).then(loses("marks")).then(learns("P")).then(learns("Q"))
    .then(do(forward(ownerLook(w, "P", "mark"), "P", 1))).then(do(forward(ownerLook(w, "Q", "mark"), "Q", 1)))
    .expect(w.records.get("a").open > 0 and Set("P", "Q").forall(p => w.ops.get(p).at == 2 and w.ops.get(p).verdict == "mark"))
    .then(do(through(w, "Q"))).then(do(through(w, "P")))
    .expect(kept(w, "a") and w.records.get("a").st == "starting" and w.records.get("a").id == w.marks.get("a").id)
    .then(rests)
    .expect(w.broken == Set())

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
    .then(learns("Q")).then(settles("Q")).then(freezes("Q"))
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
    .then(gives("P")).then(whole(lookAtMark(w, "P", NO_MARK), "P")).then(loses("marks")).then(learns("P")).then(settles("P"))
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
}
