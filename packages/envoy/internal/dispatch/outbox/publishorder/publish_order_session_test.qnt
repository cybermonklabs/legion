/// The constants of publish_order_ci, on a path that sends the session's copies as a fast batch.
module publish_order_session_test {
  import publish_order(EVENTS = 3, FAULTS = 2, STOPS = 1, SECOND = Set(1, 2, 3), MIN_BATCH = 2, EARLIER = Set(), LOOKUP = Set(1, 2, 3), DESTS = Set("topic", "session")).* from "./publish_order"

  // The topic's answers for the first two events come before the session's first, so the next two go together.
  run sessionBatchTest = init.then(commit).then(commit).then(commit).then(read("p1"))
    .then(arrive("p1", TOPIC)).then(arrive("p1", TOPIC)).then(arrive("p1", SESSION)).then(replicate)
    .then(hear("p1", TOPIC)).then(hear("p1", TOPIC)).then(hear("p1", SESSION))
    .expect(sessionBatch and process.get("p1").out.get(SESSION).events == Set(2, 3))
    .then(arrive("p1", TOPIC)).then(arrive("p1", SESSION)).then(arrive("p1", SESSION)).then(replicate)
    .then(hear("p1", TOPIC)).then(hear("p1", SESSION)).then(hear("p1", SESSION)).then(record("p1"))
    .expect(rows.marked == Set(1, 2, 3) and strictOrder and nothingLost)
}
