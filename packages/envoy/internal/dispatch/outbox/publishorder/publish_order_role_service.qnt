/// The copies of an event that go to a role through Envoy's role service, which the outbox uses where Deps.RoleSender is
/// set. The service keeps one message for each publication id, and says of each try what became of it.
module publish_order_role_service {
  pure val PROJECTS = Set("pA", "pB")
  pure val ROLES = Set("reviewer")
  pure val OWNERS = Set("o1", "o2")
  pure val LIMIT = 2

  type Dest = { project: str, role: str }
  type Event = { id: int, owner: str, seq: int }
  type Copy = { event: int, dest: Dest }
  type PublicationID = { event: int, dest: Dest, retry: int }
  type Attempt = { copy: Copy, id: PublicationID, standIn: bool }

  var events: int -> Event
  var nextEvent: int
  var tries: int
  var owed: Set[Copy]
  var standInNext: Set[Copy]
  var inFlight: Set[Attempt]
  var settled: Set[Copy]
  var ended: Set[Copy]
  var log: List[Attempt]

  def done(c: Copy): bool = settled.contains(c) or ended.contains(c)
  def keeps(id: PublicationID): bool = log.indices().exists(i => log[i].id == id)

  /// Every try of a copy has one id, the one with its payload left out too.
  def idOf(c: Copy): PublicationID = { event: events.get(c.event).id, dest: c.dest, retry: 0 }

  action init = all {
    events' = Set().mapBy(_ => { id: 0, owner: "", seq: 0 }),
    nextEvent' = 1, tries' = 0, owed' = Set(),
    standInNext' = Set(), inFlight' = Set(), settled' = Set(), ended' = Set(), log' = [],
  }

  action commit(owner: str, dest: Dest): bool = all {
    nextEvent <= LIMIT, OWNERS.contains(owner), PROJECTS.contains(dest.project), ROLES.contains(dest.role),
    events' = events.put(nextEvent, {
      id: 100 + nextEvent * 7, owner: owner,
      seq: events.keys().filter(e => events.get(e).owner == owner).size() + 1,
    }),
    nextEvent' = nextEvent + 1,
    owed' = owed.union(Set({ event: nextEvent, dest: dest })),
    tries' = tries, standInNext' = standInNext, inFlight' = inFlight, settled' = settled, ended' = ended, log' = log,
  }

  def canSend(c: Copy): bool =
    owed.contains(c) and not(done(c)) and not(inFlight.exists(a => a.copy == c)) and
      owed.forall(before =>
        events.get(before.event).owner != events.get(c.event).owner or
        before.dest != c.dest or
        events.get(before.event).id >= events.get(c.event).id or
        done(before))

  action send(c: Copy): bool = all {
    canSend(c), tries' = tries + 1,
    inFlight' = inFlight.union(Set({ copy: c, id: idOf(c), standIn: standInNext.contains(c) })),
    events' = events, nextEvent' = nextEvent, owed' = owed, standInNext' = standInNext,
    settled' = settled, ended' = ended, log' = log,
  }

  action store(a: Attempt): bool = all {
    inFlight.contains(a),
    log' = if (keeps(a.id)) log else log.append(a),
    events' = events, nextEvent' = nextEvent, tries' = tries, owed' = owed,
    standInNext' = standInNext, inFlight' = inFlight, settled' = settled, ended' = ended,
  }

  /// delivered or stored: the service has the message, from this try or an earlier one.
  action replyTaken(a: Attempt): bool = all {
    inFlight.contains(a), keeps(a.id),
    inFlight' = inFlight.exclude(Set(a)), settled' = settled.union(Set(a.copy)),
    events' = events, nextEvent' = nextEvent, tries' = tries, owed' = owed,
    standInNext' = standInNext, ended' = ended, log' = log,
  }

  /// unavailable, not_sent, no answer, or a refusal for a right that Dispatch lacks or a controller that does not run: the
  /// copy waits and goes again. An earlier try can have stored it. The next pass starts from the event's own payload.
  action replyAgain(a: Attempt): bool = all {
    inFlight.contains(a),
    inFlight' = inFlight.exclude(Set(a)), standInNext' = standInNext.exclude(Set(a.copy)),
    events' = events, nextEvent' = nextEvent, tries' = tries, owed' = owed,
    settled' = settled, ended' = ended, log' = log,
  }

  /// too_large: the copy goes once more with its payload left out, and a second one ends it.
  action replyTooLarge(a: Attempt): bool = all {
    inFlight.contains(a), not(keeps(a.id)),
    inFlight' = inFlight.exclude(Set(a)),
    standInNext' = standInNext.union(Set(a.copy)),
    ended' = if (a.standIn) ended.union(Set(a.copy)) else ended,
    events' = events, nextEvent' = nextEvent, tries' = tries, owed' = owed,
    settled' = settled, log' = log,
  }

  /// ended, or any other refusal: nothing of the copy goes again, and an earlier try can have stored it.
  action replyEnded(a: Attempt): bool = all {
    inFlight.contains(a),
    inFlight' = inFlight.exclude(Set(a)), ended' = ended.union(Set(a.copy)),
    events' = events, nextEvent' = nextEvent, tries' = tries, owed' = owed,
    standInNext' = standInNext, settled' = settled, log' = log,
  }

  val once = log.indices().forall(i => log.indices().forall(j =>
    i != j implies log[i].copy != log[j].copy))

  val laneOrder = log.indices().forall(i => log.indices().forall(j =>
    i < j and log[i].copy.dest == log[j].copy.dest and
      events.get(log[i].copy.event).owner == events.get(log[j].copy.event).owner implies
      events.get(log[i].copy.event).seq < events.get(log[j].copy.event).seq))

  /// A copy that settled is with the service.
  val settledStored = settled.forall(c => log.indices().exists(i => log[i].copy == c))

  val allSettled = nextEvent > LIMIT and owed == settled

  action step = {
    nondet e = 1.to(LIMIT).oneOf()
    nondet project = PROJECTS.oneOf()
    nondet role = ROLES.oneOf()
    nondet owner = OWNERS.oneOf()
    val dest = { project: project, role: role }
    any {
      commit(owner, dest),
      send({ event: e, dest: dest }),
      all {
        inFlight != Set(),
        nondet a = inFlight.oneOf()
        any { store(a), replyTaken(a), replyAgain(a), replyTooLarge(a), replyEnded(a) }
      },
    }
  }
}

/// Straight to the end over a try whose answer is lost after the service stored it.
module publish_order_role_service_straight {
  import publish_order_role_service as M
  pure val dest = { project: "pA", role: "reviewer" }
  pure def firstTry(e) =
    { copy: { event: e, dest: dest }, id: { event: 100 + e * 7, dest: dest, retry: 0 }, standIn: false }
  var at: int
  action init = all { M::init, at' = 0 }
  action path =
    if (at < 2) M::commit("o1", dest)
    else if (at == 2) M::send(firstTry(1).copy)
    else if (at == 3) M::store(firstTry(1))
    else if (at == 4) M::replyAgain(firstTry(1))
    else if (at == 5) M::send(firstTry(1).copy)
    else if (at == 6) M::replyTaken(firstTry(1))
    else if (at == 7) M::send(firstTry(2).copy)
    else if (at == 8) M::store(firstTry(2))
    else if (at == 9) M::replyTaken(firstTry(2))
    else M::step
  action step = all { path, at' = at + 1 }
  val allSettled = M::allSettled
}
