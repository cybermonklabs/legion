module publish_order_delivery {
  pure val OWNERS = Set("a", "b")
  pure val TOPIC = "topic"
  pure val SESSION = "session:s"
  pure val ROLE = "legacy-role:r"
  pure val KEPT = "kept:r"
  pure val HTTP = "http:intent"
  pure val WAKE = "wake:dependent"
  pure val SERVICE_A = "nats-role:project-a:r"
  pure val SERVICE_B = "nats-role:project-b:r"
  pure val DESTS = Set(TOPIC, SESSION, ROLE, KEPT, HTTP, WAKE, SERVICE_A, SERVICE_B)
  pure val LIMIT = 3

  type Event = { id: int, owner: str, seq: int }
  type Copy = { event: int, to: str }
  type MessageID = { event: int, to: str, retry: int }
  type Message = { copy: Copy, id: MessageID, standIn: bool }

  var events: int -> Event
  var nextEvent: int
  var owed: Set[Copy]
  var readCopies: Set[Copy]
  var flight: Set[Copy]
  var ids: Copy -> MessageID
  var standIns: Set[Copy]
  var settled: Set[Copy]
  var refused: Set[Copy]
  var stream: List[Message]
  var kept: Set[int]
  var failedHandover: Set[int]

  pure def copy(e: int, d: str): Copy = { event: e, to: d }
  pure def lane(d: str): str =
    if (Set(SESSION, ROLE, HTTP).contains(d)) SESSION else if (d == KEPT) ROLE else d

  def identity(c: Copy): MessageID =
    { event: if (events.keys().contains(c.event)) events.get(c.event).id else 0, to: c.to, retry: 0 }
  def stored(c: Copy): bool = stream.indices().exists(i => stream[i].copy == c)
  def storedID(id: MessageID): bool = stream.indices().exists(i => stream[i].id == id)

  action init = all {
    events' = Set().mapBy(_ => { id: 0, owner: "", seq: 0 }), nextEvent' = 1, owed' = Set(), readCopies' = Set(),
    flight' = Set(), ids' = Set().mapBy(_ => { event: 0, to: "", retry: 0 }),
    standIns' = Set(), settled' = Set(), refused' = Set(), stream' = [], kept' = Set(), failedHandover' = Set(),
  }

  action commitWithSeq(owner: str, destinations: Set[str], seq: int): bool = all {
    nextEvent <= LIMIT, OWNERS.contains(owner), destinations.subseteq(DESTS), destinations != Set(),
    events' = events.put(nextEvent, {
      id: 100 + nextEvent * 7, owner: owner, seq: seq,
    }),
    nextEvent' = nextEvent + 1,
    owed' = owed.union(destinations.map(d => copy(nextEvent, d))),
    readCopies' = readCopies, flight' = flight, ids' = ids, standIns' = standIns,
    settled' = settled, refused' = refused, stream' = stream, kept' = kept, failedHandover' = failedHandover,
  }

  action commit(owner: str, destinations: Set[str]): bool =
    commitWithSeq(owner, destinations, events.keys().filter(e => events.get(e).owner == owner).size() + 1)

  action commitRecord(owner: str, destinations: Set[str]): bool = commitWithSeq(owner, destinations, 0)

  action read = all {
    readCopies' = owed,
    events' = events, nextEvent' = nextEvent, owed' = owed, flight' = flight, ids' = ids, standIns' = standIns,
    settled' = settled, refused' = refused, stream' = stream, kept' = kept, failedHandover' = failedHandover,
  }

  action readWakes(waking: Set[int]): bool = {
    val wakes = waking.map(e => copy(e, WAKE))
    all {
      waking.subseteq(events.keys()),
      owed' = owed.union(wakes), readCopies' = owed.union(wakes),
      events' = events, nextEvent' = nextEvent, flight' = flight, ids' = ids, standIns' = standIns,
      settled' = settled, refused' = refused, stream' = stream, kept' = kept, failedHandover' = failedHandover,
    }
  }

  def canSend(e: int, d: str): bool = {
    val c = copy(e, d)
    if (not(readCopies.contains(c)) or settled.contains(c) or flight.contains(c)) false else
      owed.forall(before => events.get(before.event).owner != events.get(e).owner or
        events.get(before.event).seq >= events.get(e).seq or
        (lane(before.to) != lane(d) and before.to != TOPIC) or settled.contains(before))
  }

  action sendWithID(e: int, d: str, id: MessageID): bool = {
    val c = copy(e, d)
    all {
      canSend(e, d), flight' = flight.union(Set(c)), ids' = ids.put(c, id),
      events' = events, nextEvent' = nextEvent, owed' = owed, readCopies' = readCopies, standIns' = standIns,
      settled' = settled, refused' = refused, stream' = stream, kept' = kept, failedHandover' = failedHandover,
    }
  }

  action send(e: int, d: str): bool = sendWithID(e, d, identity(copy(e, d)))

  action store(e: int, d: str): bool = {
    val c = copy(e, d)
    val m = { copy: c, id: if (ids.keys().contains(c)) ids.get(c) else identity(c), standIn: standIns.contains(c) }
    all {
      flight.contains(c),
      stream' = if (d == KEPT or storedID(m.id)) stream else stream.append(m),
      kept' = if (d == KEPT) kept.union(Set(e)) else kept,
      events' = events, nextEvent' = nextEvent, owed' = owed, readCopies' = readCopies, flight' = flight, ids' = ids,
      standIns' = standIns, settled' = settled, refused' = refused, failedHandover' = failedHandover,
    }
  }

  action answer(e: int, d: str): bool = {
    val c = copy(e, d)
    all {
      flight.contains(c), (if (d == KEPT) kept.contains(e) else storedID(ids.get(c))),
      flight' = flight.exclude(Set(c)), settled' = settled.union(Set(c)),
      events' = events, nextEvent' = nextEvent, owed' = owed, readCopies' = readCopies, ids' = ids, standIns' = standIns,
      refused' = refused, stream' = stream, kept' = kept, failedHandover' = failedHandover,
    }
  }

  action noAnswer(e: int, d: str): bool = all {
    flight.contains(copy(e, d)), flight' = flight.exclude(Set(copy(e, d))),
    events' = events, nextEvent' = nextEvent, owed' = owed, readCopies' = readCopies, ids' = ids, standIns' = standIns,
    settled' = settled, refused' = refused, stream' = stream, kept' = kept, failedHandover' = failedHandover,
  }

  action refuse(e: int, d: str): bool = {
    val c = copy(e, d)
    val again = standIns.contains(c)
    all {
      flight.contains(c), not(stored(c)),
      standIns' = standIns.union(Set(c)),
      flight' = if (again) flight.exclude(Set(c)) else flight,
      settled' = if (again) settled.union(Set(c)) else settled,
      refused' = if (again) refused.union(Set(c)) else refused,
      events' = events, nextEvent' = nextEvent, owed' = owed, readCopies' = readCopies, ids' = ids,
      stream' = stream, kept' = kept, failedHandover' = failedHandover,
    }
  }

  action handoverFailed(e: int): bool = all {
    kept.contains(e), settled.contains(copy(e, KEPT)),
    failedHandover' = failedHandover.union(Set(e)),
    events' = events, nextEvent' = nextEvent, owed' = owed, readCopies' = readCopies, flight' = flight, ids' = ids,
    standIns' = standIns, settled' = settled, refused' = refused, stream' = stream, kept' = kept,
  }

  action drain(e: int): bool = {
    val c = copy(e, ROLE)
    all {
      kept.contains(e),
      kept.forall(before => events.get(before).owner != events.get(e).owner or
        events.get(before).seq >= events.get(e).seq or stored(copy(before, ROLE))),
      stream' = if (storedID(identity(c))) stream else stream.append({ copy: c, id: identity(c), standIn: false }),
      events' = events, nextEvent' = nextEvent, owed' = owed, readCopies' = readCopies, flight' = flight, ids' = ids,
      standIns' = standIns, settled' = settled, refused' = refused, kept' = kept, failedHandover' = failedHandover,
    }
  }

  action handover(e: int): bool = all { flight.contains(copy(e, KEPT)), drain(e) }

  val once = stream.indices().forall(i => stream.indices().forall(j =>
    i != j implies stream[i].copy != stream[j].copy))

  val inOrder = stream.indices().forall(i => stream.indices().forall(j =>
    i < j and lane(stream[i].copy.to) == lane(stream[j].copy.to) and
      events.get(stream[i].copy.event).owner == events.get(stream[j].copy.event).owner implies
      events.get(stream[i].copy.event).seq <= events.get(stream[j].copy.event).seq))

  val directOrder = stream.indices().forall(i => stream.indices().forall(j =>
    i < j and lane(stream[i].copy.to) == lane(stream[j].copy.to) and
      not(stream[i].copy.to == ROLE and kept.contains(stream[i].copy.event)) and
      not(stream[j].copy.to == ROLE and kept.contains(stream[j].copy.event)) and
      events.get(stream[i].copy.event).owner == events.get(stream[j].copy.event).owner implies
      events.get(stream[i].copy.event).seq <= events.get(stream[j].copy.event).seq))

  val sessionInOrder = stream.indices().forall(i => stream.indices().forall(j =>
    i < j and (lane(stream[i].copy.to) == SESSION or stream[i].copy.to == WAKE) and stream[j].copy.to == TOPIC and
      events.get(stream[i].copy.event).owner == events.get(stream[j].copy.event).owner implies
      events.get(stream[i].copy.event).seq <= events.get(stream[j].copy.event).seq))

  val onlyCommitted = stream.indices().forall(i =>
    events.keys().contains(stream[i].copy.event) and stream[i].id.event == events.get(stream[i].copy.event).id)

  action step = {
    nondet e = 1.to(LIMIT).oneOf()
    nondet d = DESTS.oneOf()
    any {
      all { nondet owner = OWNERS.oneOf() commit(owner, Set(d)) },
      read, send(e, d), store(e, d), answer(e, d), noAnswer(e, d), refuse(e, d),
      handoverFailed(e), handover(e), drain(e),
    }
  }
}
