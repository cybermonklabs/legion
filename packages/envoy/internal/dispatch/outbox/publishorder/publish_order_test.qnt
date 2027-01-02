/// Scripted orders of the outbox and the stream. Each fault in faults/ that manifest.json names with a run of this file
/// lets that run break the property it ends on. Only the third event goes to the session too.
module publish_order_test {
  import publish_order(EVENTS = 3, FAULTS = 4, STOPS = 1, SECOND = Set(3), MIN_BATCH = 2, DESTS = Set("topic", "session")).* from "./publish_order"

  // A fault can take a step away or add one. These take a step only where the model has it.
  action stay = all { same_process, same_rest }
  action arrivesAt(p: str, d: str): bool = if (canArrive(process.get(p).out.get(d))) arrive(p, d) else stay
  action arrives(p: str): bool = arrivesAt(p, TOPIC)
  action hears(p: str): bool = if (answered(process.get(p).out.get(TOPIC))) hear(p, TOPIC) else stay
  action replicates = if (safe < log.length()) replicate else stay
  action lands = { nondet f = late.oneOf() arriveLate(f) }

  pure def topic(e: int): Copy = { event: e, to: TOPIC }
  pure def session(e: int): Copy = { event: e, to: SESSION }

  run twoEvents = init.then(commit).then(commit)

  // The stream stored the first message of p1's batch, and the batch stopped. That event goes again alone.
  run batchAndSingleIdFormsTest = twoEvents.then(read("p1"))
    .expect(process.get("p1").out.get(TOPIC).batch)
    .then(arrive("p1", TOPIC)).then(replicate).then(stop("p1", TOPIC))
    .expect(not(process.get("p1").out.get(TOPIC).batch) and process.get("p1").out.get(TOPIC).events == Set(1))
    .then(arrive("p1", TOPIC)).then(replicates)
    .expect(inOrder)
    .expect(log == [topic(1)])

  // p1 is killed after the stream stored the first message of its batch. p2 takes the hold and sends that event alone.
  run takeoverDifferentIDTest = twoEvents.then(read("p1"))
    .expect(process.get("p1").out.get(TOPIC).batch)
    .then(arrive("p1", TOPIC)).then(replicate).then(kill("p1"))
    .then(expire).then(ask("p2")).then(readHighest("p2")).then(read("p2"))
    .expect(not(process.get("p2").out.get(TOPIC).batch) and process.get("p2").out.get(TOPIC).events == Set(1))
    .then(arrive("p2", TOPIC)).then(replicates)
    .expect(once)
    .expect(log == [topic(1)])

  // Both events wait after a send with no answer. They come due, and each is published.
  run deferredEventBecomesDueTest = twoEvents.then(rollBack).then(read("p1"))
    .then(noAnswer("p1", TOPIC)).then(record("p1"))
    .expect(rows.committed.contains(1) and rows.later.contains(1) and not(rows.marked.contains(1)) and not(published))
    .then(comeDue)
    .expect(not(rows.later.contains(1)))
    .then(read("p1")).then(arrive("p1", TOPIC)).then(replicate).then(hear("p1", TOPIC))
    .then(arrive("p1", TOPIC)).then(replicate).then(hear("p1", TOPIC)).then(record("p1"))
    .expect(published and strictOrder and nothingLost)

  // p1's batch counts p2's copy of the second event, which the stream has not committed.
  run countsAfterTheHold = twoEvents.then(read("p1")).then(lapse)
    .then(ask("p2")).then(readHighest("p2")).then(read("p2"))
    .then(arrive("p2", TOPIC)).then(replicate).then(hear("p2", TOPIC)).then(arrive("p2", TOPIC))
    .then(arrive("p1", TOPIC)).then(arrive("p1", TOPIC)).then(hear("p1", TOPIC)).then(hear("p1", TOPIC))

  run markAfterTheHoldTest = countsAfterTheHold.then(record("p1"))
    .expect(nothingLost)

  // A stop records by the same rule, and leaves the hold with the process that took it.
  run stopAfterTheHoldTest = countsAfterTheHold.then(shutDown("p1", Set()))
    .expect(nothingLost and mine("p2"))

  // p1 stops with its batch on its way, and has no answer to record.
  run stopMarksNoOpenSendTest = twoEvents.then(read("p1")).then(shutDown("p1", Set()))
    .expect(nothingLost)

  // p1 stops after the first answer of its batch. It marks that event alone, and p2 takes the hold at once. The rest of
  // the batch lands beside p2's own copy of the second event.
  run stopLeavesItsOpenSendsTest = twoEvents.then(read("p1"))
    .then(arrive("p1", TOPIC)).then(replicate).then(hear("p1", TOPIC)).then(shutDown("p1", Set()))
    .expect(and {
      rows.marked == Set(1), rows.got == Set(topic(1)), rows.later == Set(), not(hold.live), process.get("p1") == IDLE,
      late.map(f => f.events) == Set(Set(2)), nothingLost,
    })
    .then(ask("p2"))
    .expect(mine("p2"))
    .then(readHighest("p2")).then(read("p2"))
    .then(lands)
    .expect(log == [topic(1), topic(2)])
    .then(replicate).then(arrive("p2", TOPIC)).then(hear("p2", TOPIC)).then(record("p2"))
    .expect(rows.marked == Set(1, 2) and log == [topic(1), topic(2)] and strictOrder and nothingLost)

  // p1's batch had no answer before the stop, so its record can put off either event. The second stays behind the first.
  run stopAfterNoAnswerTest = twoEvents.then(read("p1")).then(noAnswer("p1", TOPIC))
    .expect(mayPutOff("p1") == Set(1, 2))
    .then(shutDown("p1", Set(1)))
    .expect(rows.later == Set(1) and rows.marked == Set())
    .then(ask("p2")).then(readHighest("p2")).then(read("p2"))
    .expect(process.get("p2").due == Set(2) and process.get("p2").out.get(TOPIC).events == Set())

  // p1 stops before the stream commits the first copy of its batch, and that copy is lost with the leader. p2 sends both.
  run stopAndLostLeaderTest = twoEvents.then(read("p1")).then(arrive("p1", TOPIC)).then(shutDown("p1", Set()))
    .expect(late.map(f => f.events) == Set(Set(2)) and rows.marked == Set() and rows.later == Set())
    .then(ask("p2")).then(readHighest("p2")).then(loseLeader)
    .expect(late == Set())
    .then(read("p2")).then(arrive("p2", TOPIC)).then(replicate).then(hear("p2", TOPIC))
    .then(arrive("p2", TOPIC)).then(replicate).then(hear("p2", TOPIC)).then(record("p2"))
    .expect(rows.marked == Set(1, 2) and strictOrder and nothingLost)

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

  // p1's hold ran out in its pass. Its batch counts p2's copy of the second event as stored, and the stream has not
  // committed that copy. The answer would free p1's session copy of the third event.
  run countsAnUncommittedCopy = twoEvents.then(commit).then(read("p1"))
    .then(arrive("p1", TOPIC)).then(replicate).then(hear("p1", TOPIC)).then(lapse)
    .then(ask("p2")).then(readHighest("p2")).then(read("p2"))
    .then(arrive("p2", TOPIC)).then(hear("p2", TOPIC)).then(arrive("p2", TOPIC))
    .then(arrive("p1", TOPIC)).then(hear("p1", TOPIC))

  // The leader is lost with that copy, and the stream stops p1's batch. A third event sent now would pass the second.
  run sendPastTheHoldTest = countsAnUncommittedCopy.then(loseLeader).then(stop("p1", TOPIC))
    .then(arrives("p1")).then(arrivesAt("p1", SESSION)).then(replicates)
    .then(noAnswer("p2", TOPIC)).then(record("p2")).then(comeDue).then(read("p2"))
    .then(arrive("p2", TOPIC)).then(replicate)
    .expect(inOrder)
    .expect(log == [topic(1), topic(2)] and strictOrder and nothingLost)

  // The answer comes after the deadline, so the pass sends nothing more and its record writes nothing. The stream can
  // still take the batch's last message, which left before.
  run aPausedHolderSendsAndRecordsNothingTest = countsAnUncommittedCopy
    .expect(process.get("p1").fenced and process.get("p1").todo.get(SESSION) == Set() and log == [topic(1), topic(2)])
    .then(arrive("p1", TOPIC)).then(replicate).then(hear("p1", TOPIC)).then(record("p1"))
    .expect(process.get("p1") == IDLE and rows.marked == Set() and rows.got == Set() and rows.later == Set())
    .expect(log == [topic(1), topic(2), topic(3)] and strictOrder)

  // Every send of the pass left under the hold, and only an answer comes after it. The record still counts the single send.
  run anAnswerAfterTheHoldIsRecordedTest = init.then(commit).then(read("p1"))
    .then(arrive("p1", TOPIC)).then(replicate).then(lapse).then(hear("p1", TOPIC)).then(record("p1"))
    .expect(rows.marked == Set(1) and nothingLost and process.get("p1") == IDLE)

  // p2's take waits for the hold's row while p1 commits and sends, and gets the hold as p1's runs out.
  run aTakeThatWaitedSendsAloneTest = init.then(ask("p2")).then(commit).then(commit).then(read("p1"))
    .then(arrive("p1", TOPIC)).then(lapse)
    .expect(mine("p2") and process.get("p2").through == -1)
    .then(readHighest("p2")).then(read("p2"))
    .expect(not(process.get("p2").out.get(TOPIC).batch) and process.get("p2").out.get(TOPIC).events == Set(1))

  // A failed record leaves the event to go again, alone, although the same process sent it.
  run aFailedRecordSendsAloneTest = twoEvents.then(read("p1"))
    .then(arrive("p1", TOPIC)).then(arrive("p1", TOPIC)).then(replicate).then(hear("p1", TOPIC)).then(hear("p1", TOPIC))
    .then(recordFails("p1"))
    .expect(rows.marked == Set() and process.get("p1").sent == Set(1, 2))
    .then(read("p1"))
    .expect(not(process.get("p1").out.get(TOPIC).batch) and process.get("p1").out.get(TOPIC).events == Set(1))
    .then(arrive("p1", TOPIC)).then(hear("p1", TOPIC)).then(arrive("p1", TOPIC)).then(hear("p1", TOPIC)).then(record("p1"))
    .expect(rows.marked == Set(1, 2) and log == [topic(1), topic(2)] and nothingLost)
}
