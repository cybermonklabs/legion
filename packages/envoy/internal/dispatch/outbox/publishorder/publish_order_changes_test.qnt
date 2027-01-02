/// The constants of publish_order_changes. Each pass reads which issues wait and whether the session's person may see the
/// project, and both can change between two passes.
module publish_order_changes_test {
  import publish_order(EVENTS = 2, FAULTS = 1, STOPS = 0, SECOND = Set(1, 2), MIN_BATCH = 3, DESTS = Set("topic", "session", "wake")).* from "./publish_order"

  pure def topic(e: int): Copy = { event: e, to: TOPIC }
  pure def session(e: int): Copy = { event: e, to: SESSION }
  pure def wake(e: int): Copy = { event: e, to: WAKE }

  // The session's person loses the access to the project after the commits. The pass leaves the recorded copies out and
  // marks the events without them, and the access that comes back sends nothing again.
  run aSessionWithoutAccessGetsNoCopyTest = init.then(commit).then(commit).then(changeAccess).then(read("p1"))
    .then(changeAccess)
    .expect(process.get("p1").recipients == Set(topic(1), topic(2)) and recorded.contains(session(2)))
    .then(arrive("p1", TOPIC)).then(replicate).then(hear("p1", TOPIC))
    .then(arrive("p1", TOPIC)).then(replicate).then(hear("p1", TOPIC)).then(record("p1"))
    .expect(published and log == [topic(1), topic(2)] and rows.unseen == Set(1, 2) and strictOrder and nothingLost)

  // The first event waits for its wake while the access is away. Once it is back, the session gets both events in order.
  run accessThatComesBackKeepsTheOrderTest = init.then(commit)
    .then(changeWakes(Set(1))).then(changeAccess).then(read("p1"))
    .then(arrive("p1", TOPIC)).then(replicate).then(hear("p1", TOPIC)).then(noAnswer("p1", WAKE)).then(record("p1"))
    .expect(rows.marked == Set() and rows.got == Set(topic(1)))
    .then(changeAccess).then(commit).then(comeDue).then(read("p1"))
    .expect(process.get("p1").out.get(TOPIC).events == Set(2) and process.get("p1").out.get(SESSION).events == Set(1))
    .then(arrive("p1", SESSION)).then(replicate).then(hear("p1", SESSION))
    .then(arrive("p1", TOPIC)).then(arrive("p1", SESSION)).then(replicate)
    .expect(log == [topic(1), session(1), topic(2), session(2)] and strictOrder)

  // The event reached its topic and the session, and its wake got no answer. It is not marked before the wake is stored too.
  run anEventSettlesWithItsWakeTest = init.then(commit).then(changeWakes(Set(1))).then(read("p1"))
    .then(arrive("p1", TOPIC)).then(arrive("p1", SESSION)).then(replicate).then(hear("p1", TOPIC)).then(hear("p1", SESSION))
    .then(noAnswer("p1", WAKE)).then(record("p1"))
    .expect(nothingLost)
    .expect(rows.marked == Set() and rows.got == Set(topic(1), session(1)) and rows.later == Set(1))
    .then(comeDue).then(read("p1"))
    .expect(DESTS.filter(d => process.get("p1").out.get(d).events != Set()) == Set(WAKE))
    .then(arrive("p1", WAKE)).then(replicate).then(hear("p1", WAKE)).then(record("p1"))
    .expect(rows.marked == Set(1) and rows.selected == Set(topic(1), session(1), wake(1)) and nothingLost and once)

  // A wake has a key of its own: it waits for the topic's earlier event, and for no session copy.
  run aWakeWaitsForTheEarlierTopicTest = init.then(commit).then(commit).then(changeWakes(Set(2))).then(read("p1"))
    .expect(process.get("p1").out.get(TOPIC).events == Set(1) and process.get("p1").out.get(WAKE).events == Set())
    .then(arrive("p1", TOPIC)).then(replicate).then(hear("p1", TOPIC))
    .expect(process.get("p1").out.get(WAKE).events == Set(2) and process.get("p1").out.get(SESSION).events == Set(1))
    .then(arrive("p1", WAKE)).then(replicate).then(hear("p1", WAKE))
    .expect(process.get("p1").out.get(SESSION).events == Set(1) and log == [topic(1), wake(2)] and once)

  // The issue no longer waits when p2 reads the event again, so the pass that marks it chose no wake.
  run aWakeThatNobodyWaitsForIsNotSentTest = init.then(commit).then(changeWakes(Set(1))).then(read("p1"))
    .then(arrive("p1", TOPIC)).then(replicate).then(kill("p1")).then(expire).then(changeWakes(Set()))
    .then(ask("p2")).then(readHighest("p2")).then(read("p2"))
    .then(arrive("p2", TOPIC)).then(hear("p2", TOPIC)).then(arrive("p2", SESSION)).then(replicate).then(hear("p2", SESSION))
    .then(record("p2"))
    .expect(rows.marked == Set(1) and rows.selected == Set(topic(1), session(1)) and nothingLost and once)
}
