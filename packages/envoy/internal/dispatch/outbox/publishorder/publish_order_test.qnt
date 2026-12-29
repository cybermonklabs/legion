/// Scripted orders of the outbox and the stream. Each fault in faults/ that manifest.json names with a run of this file
/// lets that run break the property it ends on. Only the third event goes to the session too.
module publish_order_test {
  import publish_order(EVENTS = 3, FAULTS = 4, SECOND = Set(3), MIN_BATCH = 2, EARLIER = Set()).* from "./publish_order"

  // A fault can take a step away or add one. These take a step only where the model has it.
  action stay = all { same_process, same_rest }
  action arrives(p: str): bool = if (canArrive(process.get(p).out.get(TOPIC))) arrive(p, TOPIC) else stay
  action hears(p: str): bool = if (answered(process.get(p).out.get(TOPIC))) hear(p, TOPIC) else stay
  action replicates = if (safe < log.length()) replicate else stay

  pure def topic(e: int): Copy = { event: e, to: TOPIC }
  pure def session(e: int): Copy = { event: e, to: SESSION }

  run twoEvents = init.then(commit).then(commit)

  // p1's batch counts p2's copy of the second event, which the stream has not committed.
  run markAfterTheHoldTest = twoEvents.then(read("p1")).then(lapse)
    .then(ask("p2")).then(readHighest("p2")).then(read("p2"))
    .then(arrive("p2", TOPIC)).then(replicate).then(hear("p2", TOPIC)).then(arrive("p2", TOPIC))
    .then(arrive("p1", TOPIC)).then(arrive("p1", TOPIC)).then(hear("p1", TOPIC)).then(hear("p1", TOPIC))
    .then(record("p1"))
    .expect(nothingLost)

  // p1 has no answer for its batch, whose messages the stream has not committed.
  run batchOfSentEventsTest = twoEvents.then(read("p1")).then(arrive("p1", TOPIC)).then(arrive("p1", TOPIC))
    .then(noAnswer("p1", TOPIC)).then(record("p1")).then(comeDue).then(read("p1"))
    .then(arrives("p1")).then(arrives("p1")).then(hears("p1")).then(hears("p1")).then(record("p1"))
    .expect(nothingLost)

  // p2 begins its take before the two events commit, and gets the hold after p1 sent them.
  run highestIdReadInTheTakeTest = init.then(ask("p2")).then(commit).then(commit)
    .then(read("p1")).then(arrive("p1", TOPIC)).then(arrive("p1", TOPIC)).then(lapse)
    .then(if (process.get("p2").through == -1) readHighest("p2") else stay).then(read("p2"))
    .then(arrives("p2")).then(arrives("p2")).then(hears("p2")).then(hears("p2")).then(record("p2"))
    .expect(nothingLost)

  // The leader is lost with the first message of p1's batch, and the second is still on its way.
  run batchPastAGapTest = twoEvents.then(read("p1")).then(arrive("p1", TOPIC)).then(loseLeader)
    .then(arrives("p1")).then(replicates).then(noAnswer("p1", TOPIC)).then(record("p1"))
    .then(comeDue).then(read("p1")).then(arrive("p1", TOPIC)).then(replicate)
    .expect(inOrder)

  // p1's hold ran out in its pass. Its batch counts p2's copy of the second event as stored, which frees p1's session
  // copy of the third, and the stream has not committed that copy of the second.
  run countsAnUncommittedCopy = twoEvents.then(commit).then(read("p1"))
    .then(arrive("p1", TOPIC)).then(replicate).then(hear("p1", TOPIC)).then(lapse)
    .then(ask("p2")).then(readHighest("p2")).then(read("p2"))
    .then(arrive("p2", TOPIC)).then(hear("p2", TOPIC)).then(arrive("p2", TOPIC))
    .then(arrive("p1", TOPIC)).then(hear("p1", TOPIC))

  // The lost copy comes after p1's third event at both destinations. Exactly those two pairs are excused.
  run lostCopyIsExcusedTest = countsAnUncommittedCopy.then(loseLeader).then(stop("p1", TOPIC))
    .then(arrive("p1", TOPIC)).then(arrive("p1", SESSION)).then(replicate)
    .expect(strictOrder)
    .then(noAnswer("p2", TOPIC)).then(record("p2")).then(comeDue).then(read("p2"))
    .then(arrive("p2", TOPIC)).then(replicate)
    .expect(and {
      log == [topic(1), topic(3), session(3), topic(2)],
      residual == Set({ later: topic(3), lost: topic(2) }, { later: session(3), lost: topic(2) }),
      not(strictOrder), inOrder, sessionInOrder, nothingLost,
    })

  // The same turn of events, but the second sender stops and the leader stays: nothing is lost, and nothing is excused.
  run noLossIsNoExcuseTest = countsAnUncommittedCopy.then(kill("p2")).then(arrive("p1", SESSION)).then(replicate)
    .expect(residual == Set() and strictOrder)

  // A pair goes with its later copy, so what comes after that is excused nothing.
  run excuseEndsWithItsCopyTest = countsAnUncommittedCopy.then(loseLeader).then(arrive("p1", SESSION))
    .expect(residual == Set({ later: session(3), lost: topic(2) }))
    .then(loseLeader)
    .expect(residual == Set())

  // The exception for one copy, whose third event is in the topic before the second.
  pure val PAIR = Set({ later: topic(3), lost: topic(2) })

  // One pair excuses its own two copies, at their own destinations, and no other order and no second copy.
  run onePairExcusesNothingElseTest = init.expect(and {
    inversions([topic(1), topic(3), topic(2)]).excusedBy(PAIR),
    not(inversions([topic(3), topic(2), topic(1)]).excusedBy(PAIR)),
    not(inversions([topic(3), topic(1)]).excusedBy(PAIR)),
    not(inversions([topic(1), session(3), topic(2)]).excusedBy(PAIR)),
    not(inversions([topic(2), topic(3), topic(2)]).excusedBy(PAIR)),
    not(inversions([topic(3), topic(3)]).excusedBy(PAIR)),
  })
}
