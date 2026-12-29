/// The constants of publish_order_handover: p1 runs the earlier build, and only p2 sends the first event to the session.
module publish_order_handover_test {
  import publish_order(EVENTS = 2, FAULTS = 1, STOPS = 1, SECOND = Set(1, 2), MIN_BATCH = 3, EARLIER = Set("p1"), SECOND_EARLIER = Set(2)).* from "./publish_order"

  pure def topic(e: int): Copy = { event: e, to: TOPIC }
  pure def session(e: int): Copy = { event: e, to: SESSION }

  // p1 stops before the stream commits its first copy, and that copy is lost with the leader. p2 sends everything.
  run stopAndLostLeaderTest = init.then(commit).then(commit).then(read("p1")).then(arrive("p1", TOPIC))
    .then(shutDown("p1", Set()))
    .expect(late == Set() and rows.marked == Set() and rows.later == Set())
    .then(ask("p2")).then(readHighest("p2")).then(loseLeader).then(read("p2"))
    .then(arrive("p2", TOPIC)).then(arrive("p2", SESSION)).then(replicate)
    .then(hear("p2", TOPIC)).then(hear("p2", SESSION))
    .then(arrive("p2", TOPIC)).then(arrive("p2", SESSION)).then(replicate)
    .then(hear("p2", TOPIC)).then(hear("p2", SESSION)).then(record("p2"))
    .expect(published and strictOrder and nothingLost and everyDestination)

  // p1 marks the first event, which p2 would have sent to the session too. Nothing sends that copy any more.
  run copyOfOneBuildIsMissedTest = init.then(commit).then(read("p1"))
    .then(arrive("p1", TOPIC)).then(replicate).then(hear("p1", TOPIC)).then(record("p1"))
    .expect(rows.marked == Set(1) and nothingLost and not(everyDestination))

  // p1 is killed before its record, so p2 sends both events again. Its session copy of the first comes after p1's of the
  // second.
  run copyOfOneBuildIsLateTest = init.then(commit).then(commit).then(read("p1"))
    .then(arrive("p1", TOPIC)).then(replicate).then(hear("p1", TOPIC))
    .then(arrive("p1", TOPIC)).then(arrive("p1", SESSION)).then(replicate)
    .then(kill("p1")).then(expire).then(ask("p2")).then(readHighest("p2")).then(read("p2"))
    .then(arrive("p2", SESSION)).then(replicate)
    .expect(and {
      log == [topic(1), topic(2), session(2), session(1)],
      not(strictOrder), sharedOrder, nothingLost,
    })
}
