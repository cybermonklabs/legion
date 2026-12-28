// -*- mode: Bluespec; -*-
/// Scripted orders of events of the owner and of a soft claim. Each run is the order that one planted fault needs: the
/// rule refuses it here, and the patch in faults/ that manifest.json names with the run lets it
/// through and breaks the property that the run ends on.
module suspended_marks_owner_test {
  import suspended_marks.* from "./suspended_marks"
  import suspended_marks_acts.* from "./suspended_marks_acts"

  // "Nothing waits" for the first mark still lies there when the second mark is set.
  run answerWithoutTheIdTest = from(ready).then(marks("P")).then(answers("F")).then(hearsAll("P"))
    .then(gives("P")).then(ends("P")).then(mails).then(marks("P")).then(hearsAll("P")).then(whole(freeze(w, "P"), "P"))
    .expect(frozenMissedNothing)

  // P is about to end the first mark. Its successor Q has set a second one and frozen the agent.
  run endWithoutItsConditionTest = from(late).then(steps("P", 2))
    .then(ends("Q")).then(freezes("Q")).then(steps("P", 1)).then(claims)
    .expect(markedKeepsRole)
  run endJudgedBeforeTheKeyTest = from(late).then(steps("P", 1))
    .then(ends("Q")).then(freezes("Q")).then(steps("P", 2)).then(claims)
    .expect(markedKeepsRole)

  // The servers lose the first mark without a word, and Q's new mark gets its number. So P's end takes Q's
  // mark away, which the design accepts until the next mark. The new mark itself counts as any other.
  run endAfterAQuietLossTest = from(late).then(steps("P", 2)).then(do(loseQuietly(w, "a"))).then(hearsAll("Q")).then(freezes("Q"))
    .expect(w.quiet == Set() and kept(w, "a"))
    .then(steps("P", 1))
    .expect(w.quiet == Set("a") and not(kept(w, "a")))
    .then(claims)
    .expect(markedKeepsRole)

  // P has heard both answers. Before it freezes the agent, Q gives the suspend up and ends the mark.
  run freezeByAnOldProcessTest = from(marked).then(answers("F")).then(hearsAll("P")).then(do(freeze(w, "P")))
    .then(hearsAll("Q")).then(gives("Q")).then(ends("Q")).then(steps("P", 1)).then(claims)
    .expect(markedKeepsRole)

  // Between the claim's two reads the owner puts its mark and `complete` into the new store.
  run markReadBeforeCompleteTest = from(asleep).then(loses("marks")).then(do(claim(w, "a")))
    .then(steps("claim", 1)).then(whole(recover(w, "P"), "P")).then(steps("claim", 3))
    .expect(markedKeepsRole)

  // The claim begins while the agent sleeps. The agent wakes and works again before the claim goes on.
  run silenceReadBeforeTheMarkTest = from(asleep).then(mails).then(looks("F")).then(hearsAll("P"))
    .then(do(claim(w, "a"))).then(steps("claim", 1))
    .then(do(startAgent(wake(w, "P"), "P"))).then(whole(signIn(w, "a"), "sign")).then(do(seeAgent(w, "P"))).then(ends("P"))
    .then(steps("claim", 3))
    .expect(workingKeepsRole)

  // The owner stops between two of its writes after a loss.
  run completeBeforeTheMarksTest = from(asleep).then(loses("marks")).then(do(recover(w, "P")))
    .then(steps("P", 2)).then(do(stop(w, "P"))).then(claims)
    .expect(markedKeepsRole)

  // The servers lose the mark, and the owner's reader breaks before the changes of both answers come.
  run ownerNeverReadsAllTest = from(ready).then(freezes("P")).then(do(loseQuietly(w, "a"))).then(mails).then(answers("F"))
    .then(do(breakReader(w, "P"))).then(rests)
    .expect(frozenHearsMail)

  // Mail woke the owner, and the agent that it started has not signed in yet.
  run endBeforeTheAgentHasSignedInTest = from(asleep).then(mails).then(looks("F")).then(hearsAll("P"))
    .then(do(startAgent(wake(w, "P"), "P"))).then(ends("P")).then(claims)
    .expect(markedKeepsRole)

  // The operator ends a mark, and the owner, still suspending, writes its mark again.
  run markWrittenAgainUnderItsIdTest = from(marked).then(whole(operatorEnds(w, "a"), "O"))
    .then(hearsAll("P")).then(whole(mark(w, "P"), "P"))
    .expect(endHolds)

  // The servers lose the mark while its agent starts, and no machine lets the agent sign in.
  run startingAgentIsNotMarkedAgainTest = from(alone).then(mails).then(looks("F")).then(hearsAll("P"))
    .then(do(startAgent(wake(w, "P"), "P"))).then(do(loseQuietly(w, "a"))).then(rests)
    .expect(markedKeepsRole)
}
