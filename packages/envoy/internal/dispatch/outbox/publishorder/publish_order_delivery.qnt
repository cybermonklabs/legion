/// The outbox's sends for two owners over each kind of destination, one at a time: which send waits for which, what a
/// refusal comes to, and when an event is marked. An event's id comes from one sequence for all owners, and its place
/// from its own owner's. publish_order.qnt has the hold, the batches and the stream's faults.
module publish_order_delivery {
  pure val OWNERS = Set("a", "b")
  pure val TOPIC = "topic"
  pure val SESSION = "session:s"
  pure val ROLE = "legacy-role:r"   // a forward to a role that the session holds
  pure val KEPT = "kept:r"          // a copy that waits for the role's next holder
  pure val HTTP = "http:intent"     // a mention of the session, relayed to its listener
  pure val WAKE = "wake:dependent"  // the topic of an issue that waits for the owner's
  pure val SERVICE_A = "nats-role:project-a:r"
  pure val SERVICE_B = "nats-role:project-b:r"
  pure val DESTS = Set(TOPIC, SESSION, ROLE, KEPT, HTTP, WAKE, SERVICE_A, SERVICE_B)
  pure val LIMIT = 3

  type Event = { id: int, owner: str, seq: int }
  type Copy = { event: int, to: str }
  type MessageID = { event: int, to: str, retry: int }
  type Message = { copy: Copy, id: MessageID, standIn: bool }

  var events: int -> Event
  var open: Set[int]          // the events whose transaction is open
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
  var marked: Set[int]

  pure def copy(e: int, d: str): Copy = { event: e, to: d }

  /// The key of a send: an owner's sends with one key go one after another.
  pure def lane(d: str): str =
    if (Set(SESSION, ROLE, HTTP).contains(d)) SESSION else if (d == KEPT) ROLE else d

  /// Who reads what a send stored.
  pure def reader(d: str): str = if (Set(SESSION, ROLE, HTTP).contains(d)) SESSION else d

  def identity(c: Copy): MessageID =
    { event: if (events.keys().contains(c.event)) events.get(c.event).id else 0, to: c.to, retry: 0 }
  def stored(c: Copy): bool = stream.indices().exists(i => stream[i].copy == c)
  def delivered(c: Copy): bool = if (c.to == KEPT) kept.contains(c.event) else stored(c)
  def storedID(id: MessageID): bool = stream.indices().exists(i => stream[i].id == id)

  action init = all {
    events' = Set().mapBy(_ => { id: 0, owner: "", seq: 0 }), nextEvent' = 1, owed' = Set(), readCopies' = Set(),
    flight' = Set(), ids' = Set().mapBy(_ => { event: 0, to: "", retry: 0 }),
    standIns' = Set(), settled' = Set(), refused' = Set(), stream' = [], kept' = Set(), failedHandover' = Set(),
    open' = Set(), marked' = Set(),
  }

  /// A transaction locks its owner before it takes the event's id and sequence.
  def canBegin(owner: str): bool = not(open.exists(e => events.get(e).owner == owner))

  def nextSeq(owner: str): int = events.keys().filter(e => events.get(e).owner == owner).size() + 1

  action write(owner: str, destinations: Set[str], seq: int, stillOpen: bool): bool = all {
    nextEvent <= LIMIT, OWNERS.contains(owner), destinations.subseteq(DESTS), destinations != Set(), canBegin(owner),
    events' = events.put(nextEvent, {
      id: 100 + nextEvent * 7, owner: owner, seq: seq,
    }),
    open' = if (stillOpen) open.union(Set(nextEvent)) else open,
    nextEvent' = nextEvent + 1,
    owed' = owed.union(destinations.map(d => copy(nextEvent, d))),
    readCopies' = readCopies, flight' = flight, ids' = ids, standIns' = standIns,
    settled' = settled, refused' = refused, stream' = stream, kept' = kept, failedHandover' = failedHandover, marked' = marked,
  }

  action commit(owner: str, destinations: Set[str]): bool = write(owner, destinations, nextSeq(owner), false)

  action commitRecord(owner: str, destinations: Set[str]): bool = write(owner, destinations, 0, false)

  action begin(owner: str, destinations: Set[str]): bool = write(owner, destinations, nextSeq(owner), true)

  action finish(e: int): bool = all {
    open.contains(e), open' = open.exclude(Set(e)),
    events' = events, nextEvent' = nextEvent, owed' = owed, readCopies' = readCopies, flight' = flight, ids' = ids,
    standIns' = standIns, settled' = settled, refused' = refused, stream' = stream, kept' = kept,
    failedHandover' = failedHandover, marked' = marked,
  }

  /// The owner's next event takes the sequence again, and no event takes the id.
  action rollBack(e: int): bool = all {
    open.contains(e), open' = open.exclude(Set(e)),
    events' = events.keys().exclude(Set(e)).mapBy(k => events.get(k)),
    owed' = owed.filter(c => c.event != e),
    nextEvent' = nextEvent, readCopies' = readCopies, flight' = flight, ids' = ids,
    standIns' = standIns, settled' = settled, refused' = refused, stream' = stream, kept' = kept,
    failedHandover' = failedHandover, marked' = marked,
  }

  def readable: Set[Copy] = owed.filter(c => not(open.contains(c.event)))

  action read = all {
    readCopies' = readable,
    events' = events, open' = open, nextEvent' = nextEvent, owed' = owed, flight' = flight, ids' = ids, standIns' = standIns,
    settled' = settled, refused' = refused, stream' = stream, kept' = kept, failedHandover' = failedHandover, marked' = marked,
  }

  action readWakes(waking: Set[int]): bool = {
    val wakes = waking.map(e => copy(e, WAKE))
    all {
      waking.subseteq(events.keys().exclude(open).exclude(marked)),
      owed' = owed.union(wakes), readCopies' = readable.union(wakes),
      events' = events, open' = open, nextEvent' = nextEvent, flight' = flight, ids' = ids, standIns' = standIns,
      settled' = settled, refused' = refused, stream' = stream, kept' = kept, failedHandover' = failedHandover, marked' = marked,
    }
  }

  /// A pass takes an owner's events by id. A send waits for each earlier send of its key and for each earlier topic send.
  def canSend(e: int, d: str): bool = {
    val c = copy(e, d)
    if (not(readCopies.contains(c)) or settled.contains(c) or flight.contains(c)) false else
      readCopies.forall(before => events.get(before.event).owner != events.get(e).owner or
        events.get(before.event).id >= events.get(e).id or
        (lane(before.to) != lane(d) and before.to != TOPIC) or settled.contains(before))
  }

  action sendWithID(e: int, d: str, id: MessageID): bool = {
    val c = copy(e, d)
    all {
      canSend(e, d), flight' = flight.union(Set(c)), ids' = ids.put(c, id),
      events' = events, open' = open, nextEvent' = nextEvent, owed' = owed, readCopies' = readCopies, standIns' = standIns,
      settled' = settled, refused' = refused, stream' = stream, kept' = kept, failedHandover' = failedHandover, marked' = marked,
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
      events' = events, open' = open, nextEvent' = nextEvent, owed' = owed, readCopies' = readCopies, flight' = flight, ids' = ids,
      standIns' = standIns, settled' = settled, refused' = refused, failedHandover' = failedHandover, marked' = marked,
    }
  }

  action answer(e: int, d: str): bool = {
    val c = copy(e, d)
    all {
      flight.contains(c), (if (d == KEPT) kept.contains(e) else storedID(ids.get(c))),
      flight' = flight.exclude(Set(c)), settled' = settled.union(Set(c)),
      events' = events, open' = open, nextEvent' = nextEvent, owed' = owed, readCopies' = readCopies, ids' = ids, standIns' = standIns,
      refused' = refused, stream' = stream, kept' = kept, failedHandover' = failedHandover, marked' = marked,
    }
  }

  /// The next pass sends the event's own payload again.
  action noAnswer(e: int, d: str): bool = all {
    flight.contains(copy(e, d)), flight' = flight.exclude(Set(copy(e, d))), standIns' = standIns.exclude(Set(copy(e, d))),
    events' = events, open' = open, nextEvent' = nextEvent, owed' = owed, readCopies' = readCopies, ids' = ids,
    settled' = settled, refused' = refused, stream' = stream, kept' = kept, failedHandover' = failedHandover, marked' = marked,
  }

  /// A refused copy goes once more in its place with its payload left out. A second refusal is final, and settles the copy.
  action refuse(e: int, d: str): bool = {
    val c = copy(e, d)
    val again = standIns.contains(c)
    all {
      flight.contains(c), not(delivered(c)),
      standIns' = standIns.union(Set(c)),
      flight' = if (again) flight.exclude(Set(c)) else flight,
      settled' = if (again) settled.union(Set(c)) else settled,
      refused' = if (again) refused.union(Set(c)) else refused,
      events' = events, open' = open, nextEvent' = nextEvent, owed' = owed, readCopies' = readCopies, ids' = ids,
      stream' = stream, kept' = kept, failedHandover' = failedHandover, marked' = marked,
    }
  }

  action handoverFailed(e: int): bool = all {
    kept.contains(e), settled.contains(copy(e, KEPT)),
    failedHandover' = failedHandover.union(Set(e)), marked' = marked,
    events' = events, open' = open, nextEvent' = nextEvent, owed' = owed, readCopies' = readCopies, flight' = flight, ids' = ids,
    standIns' = standIns, settled' = settled, refused' = refused, stream' = stream, kept' = kept,
  }

  action drain(e: int): bool = {
    val c = copy(e, ROLE)
    all {
      kept.contains(e),
      kept.forall(before => events.get(before).owner != events.get(e).owner or
        events.get(before).seq >= events.get(e).seq or stored(copy(before, ROLE))),
      stream' = if (storedID(identity(c))) stream else stream.append({ copy: c, id: identity(c), standIn: false }),
      events' = events, open' = open, nextEvent' = nextEvent, owed' = owed, readCopies' = readCopies, flight' = flight, ids' = ids,
      standIns' = standIns, settled' = settled, refused' = refused, kept' = kept, failedHandover' = failedHandover, marked' = marked,
    }
  }

  action handover(e: int): bool = all { flight.contains(copy(e, KEPT)), drain(e) }

  /// Each copy that the last pass chose for e reached its destination or was refused for good.
  def canMark(e: int): bool = {
    val chosen = readCopies.filter(c => c.event == e)
    not(marked.contains(e)) and chosen != Set() and chosen.subseteq(settled)
  }

  action mark(e: int): bool = all {
    canMark(e), marked' = marked.union(Set(e)),
    events' = events, open' = open, nextEvent' = nextEvent, owed' = owed, readCopies' = readCopies, flight' = flight,
    ids' = ids, standIns' = standIns, settled' = settled, refused' = refused, stream' = stream, kept' = kept,
    failedHandover' = failedHandover,
  }

  val once = stream.indices().forall(i => stream.indices().forall(j =>
    i != j implies stream[i].copy != stream[j].copy))

  pure def drained(m: Message, waited: Set[int]): bool = m.copy.to == ROLE and waited.contains(m.copy.event)

  def sameOwner(a: Message, b: Message): bool = events.get(a.copy.event).owner == events.get(b.copy.event).owner
  def notAfter(a: Message, b: Message): bool = events.get(a.copy.event).seq <= events.get(b.copy.event).seq

  /// Each reader gets an owner's events in the owner's sequence.
  val inOrder = stream.indices().forall(i => stream.indices().forall(j =>
    i < j and reader(stream[i].copy.to) == reader(stream[j].copy.to) and sameOwner(stream[i], stream[j]) implies
      notAfter(stream[i], stream[j])))

  /// The same without the copies that a role's lane kept.
  val directOrder = stream.indices().forall(i => stream.indices().forall(j =>
    i < j and reader(stream[i].copy.to) == reader(stream[j].copy.to) and sameOwner(stream[i], stream[j]) and
      not(drained(stream[i], kept)) and not(drained(stream[j], kept)) implies notAfter(stream[i], stream[j])))

  /// No other key gets an event before the topic has each earlier one. A kept copy is not in the stream, so for it each
  /// earlier topic copy is settled.
  val sessionInOrder = and {
    stream.indices().forall(i => stream.indices().forall(j =>
      i < j and stream[i].copy.to != TOPIC and stream[j].copy.to == TOPIC and sameOwner(stream[i], stream[j]) implies
        notAfter(stream[i], stream[j]))),
    kept.forall(e => owed.forall(c =>
      c.to == TOPIC and events.get(c.event).owner == events.get(e).owner and events.get(c.event).id < events.get(e).id
        implies settled.contains(c))),
  }

  /// Nothing sends a marked event again, so by then each copy owed has its answer or was refused for good. A copy that is
  /// stored and has no answer is not settled.
  val settledWhole = owed.filter(c => marked.contains(c.event)).forall(c =>
    settled.contains(c) and (delivered(c) or refused.contains(c)))

  val refusedIsFinal = refused.forall(c => not(delivered(c)))

  val onlyCommitted = stream.indices().forall(i =>
    events.keys().contains(stream[i].copy.event) and not(open.contains(stream[i].copy.event)) and stream[i].id.event == events.get(stream[i].copy.event).id)

  action step = {
    nondet e = 1.to(LIMIT).oneOf()
    nondet d = DESTS.oneOf()
    any {
      all { nondet owner = OWNERS.oneOf() any { commit(owner, Set(d)), begin(owner, Set(d)) } },
      finish(e), rollBack(e), mark(e), read, send(e, d), store(e, d), answer(e, d), noAnswer(e, d), refuse(e, d),
      handoverFailed(e), handover(e), drain(e),
    }
  }
}
