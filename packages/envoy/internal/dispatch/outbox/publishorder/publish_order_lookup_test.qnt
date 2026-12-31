/// The constants of publish_order_lookup. commit records an event's recipients, commitUnrecorded leaves them to each pass's
/// lookup, and a wake for a waiting issue is looked up for every event.
module publish_order_lookup_test {
  import publish_order(EVENTS = 2, FAULTS = 1, STOPS = 0, SECOND = Set(2), MIN_BATCH = 3, EARLIER = Set(), LOOKUP = Set(2), DESTS = Set("topic", "session", "wake")).* from "./publish_order"

  pure def topic(e: int): Copy = { event: e, to: TOPIC }
  pure def session(e: int): Copy = { event: e, to: SESSION }
  pure def wake(e: int): Copy = { event: e, to: WAKE }

  run aRecordedRecipientOutlivesTheLookupTest = init.then(commit).then(commit)
    .expect(recorded.contains(session(2)))
    .then(changeLookup(Set()))
    .then(read("p1"))
    .expect(process.get("p1").recipients == Set(topic(1), topic(2), session(2)))

  run aPassKeepsItsOwnLookupTest = init.then(commitUnrecorded).then(commitUnrecorded).then(read("p1"))
    .then(changeLookup(Set(1, 2)))
    .expect(process.get("p1").recipients == Set(topic(1), topic(2), session(2)) and recorded == Set(topic(1), topic(2)))

  // The event reached its topic, and its wake got no answer. It is not marked before the wake is stored too.
  run anEventSettlesWithItsWakeTest = init.then(commit).then(changeWakes(Set(1))).then(read("p1"))
    .then(arrive("p1", TOPIC)).then(replicate).then(hear("p1", TOPIC)).then(noAnswer("p1", WAKE)).then(record("p1"))
    .expect(nothingLost)
    .expect(rows.marked == Set() and rows.got == Set(topic(1)) and rows.later == Set(1))
    .then(comeDue).then(read("p1"))
    .expect(process.get("p1").out.get(TOPIC).events == Set() and process.get("p1").out.get(WAKE).events == Set(1))
    .then(arrive("p1", WAKE)).then(replicate).then(hear("p1", WAKE)).then(record("p1"))
    .expect(rows.marked == Set(1) and rows.selected == Set(topic(1), wake(1)) and nothingLost and once)

  // A wake has a key of its own: it waits for the topic's earlier event, and for no session copy.
  run aWakeWaitsForTheEarlierTopicTest = init.then(commit).then(commit).then(changeWakes(Set(2))).then(read("p1"))
    .expect(process.get("p1").out.get(TOPIC).events == Set(1) and process.get("p1").out.get(WAKE).events == Set())
    .then(arrive("p1", TOPIC)).then(replicate).then(hear("p1", TOPIC))
    .expect(process.get("p1").out.get(WAKE).events == Set(2) and process.get("p1").out.get(SESSION).events == Set(2))
    .then(arrive("p1", WAKE)).then(replicate).then(hear("p1", WAKE))
    .expect(process.get("p1").out.get(SESSION).events == Set(2) and log == [topic(1), wake(2)] and once)

  // The issue no longer waits when p2 reads the event again, so the pass that marks it chose no wake.
  run aWakeThatNobodyWaitsForIsNotSentTest = init.then(commit).then(changeWakes(Set(1))).then(read("p1"))
    .then(arrive("p1", TOPIC)).then(replicate).then(kill("p1")).then(expire).then(changeWakes(Set()))
    .then(ask("p2")).then(readHighest("p2")).then(read("p2"))
    .then(arrive("p2", TOPIC)).then(hear("p2", TOPIC)).then(record("p2"))
    .expect(rows.marked == Set(1) and rows.selected == Set(topic(1)) and nothingLost and once)

  // p1 sends the second event's session copy and is killed before its record. p2's lookup finds the session for the first
  // event too, and sends that copy after it.
  run aLaterLookupBreaksTheOrderTest = init.then(commitUnrecorded).then(commitUnrecorded).then(read("p1"))
    .then(arrive("p1", TOPIC)).then(replicate).then(hear("p1", TOPIC))
    .then(arrive("p1", TOPIC)).then(arrive("p1", SESSION)).then(replicate)
    .then(kill("p1")).then(expire).then(changeLookup(Set(1, 2)))
    .then(ask("p2")).then(readHighest("p2")).then(read("p2"))
    .then(arrive("p2", SESSION)).then(replicate)
    .expect(log == [topic(1), topic(2), session(2), session(1)] and not(inOrder) and once and sessionInOrder)

  // The same turn of events with the recipients recorded at each commit.
  run recordedRecipientsKeepTheOrderTest = init.then(commit).then(commit).then(read("p1"))
    .then(arrive("p1", TOPIC)).then(replicate).then(hear("p1", TOPIC))
    .then(arrive("p1", TOPIC)).then(arrive("p1", SESSION)).then(replicate)
    .then(kill("p1")).then(expire).then(changeLookup(Set(1, 2)))
    .then(ask("p2")).then(readHighest("p2")).then(read("p2"))
    .then(arrive("p2", TOPIC)).then(hear("p2", TOPIC)).then(arrive("p2", TOPIC)).then(arrive("p2", SESSION))
    .then(hear("p2", TOPIC)).then(hear("p2", SESSION)).then(record("p2"))
    .expect(published and log == [topic(1), topic(2), session(2)] and strictOrder and nothingLost)
}
