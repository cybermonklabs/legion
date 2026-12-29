/// Unintegrated stand-in boundary for the proposed NATS role-service contract.
/// The outbox at this commit has no role-service client or Deps.RoleSender; this module specifies
/// only the proposed contract boundary and makes no claim that the product implements it yet.
module publish_order_role_service {
  pure val PROJECTS = Set("pA", "pB")
  pure val ROLES = Set("reviewer")
  pure val OWNERS = Set("o1", "o2")
  pure val LIMIT = 2

  type Dest = { project: str, role: str }
  type Event = { id: int, owner: str, seq: int }
  type Lane = { owner: str, dest: Dest }
  type Copy = { event: int, dest: Dest }
  type Attempt = { copy: Copy, msgId: int, standIn: bool }

  var events: int -> Event
  var nextEvent: int
  var nextMsgId: int
  var owed: Set[Copy]
  var activeId: Copy -> int
  var standInNext: Set[Copy]
  var inFlight: Set[Attempt]
  var settled: Set[Copy]
  var ended: Set[Copy]
  var log: List[Attempt]

  pure def laneOf(owner: str, dest: Dest): Lane = { owner: owner, dest: dest }
  def copyKey(e: int, dest: Dest): Copy = { event: e, dest: dest }
  def done(c: Copy): bool = settled.contains(c) or ended.contains(c)
  def hasMsgId(id: int): bool = log.indices().exists(i => log[i].msgId == id)

  action init = all {
    events' = Set().mapBy(_ => { id: 0, owner: "", seq: 0 }),
    nextEvent' = 1, nextMsgId' = 1, owed' = Set(),
    activeId' = Set().mapBy(_ => 0),
    standInNext' = Set(), inFlight' = Set(), settled' = Set(), ended' = Set(), log' = [],
  }

  action commit(owner: str, dest: Dest): bool = all {
    nextEvent <= LIMIT, OWNERS.contains(owner), PROJECTS.contains(dest.project), ROLES.contains(dest.role),
    events' = events.put(nextEvent, {
      id: 100 + nextEvent * 7, owner: owner,
      seq: events.keys().filter(e => events.get(e).owner == owner).size() + 1,
    }),
    nextEvent' = nextEvent + 1,
    owed' = owed.union(Set(copyKey(nextEvent, dest))),
    nextMsgId' = nextMsgId, activeId' = activeId, standInNext' = standInNext,
    inFlight' = inFlight, settled' = settled, ended' = ended, log' = log,
  }

  def canSend(c: Copy): bool =
    owed.contains(c) and not(done(c)) and not(inFlight.exists(a => a.copy == c)) and
      owed.forall(before =>
        events.get(before.event).owner != events.get(c.event).owner or
        before.dest != c.dest or
        events.get(before.event).seq >= events.get(c.event).seq or
        done(before))

  action send(c: Copy): bool = {
    val reuse = activeId.keys().contains(c)
    val id = if (reuse) activeId.get(c) else nextMsgId
    all {
      canSend(c),
      activeId' = if (reuse) activeId else activeId.put(c, id),
      nextMsgId' = if (reuse) nextMsgId else nextMsgId + 1,
      inFlight' = inFlight.union(Set({ copy: c, msgId: id, standIn: standInNext.contains(c) })),
      events' = events, nextEvent' = nextEvent, owed' = owed, standInNext' = standInNext,
      settled' = settled, ended' = ended, log' = log,
    }
  }

  action store(a: Attempt): bool = all {
    inFlight.contains(a),
    log' = if (hasMsgId(a.msgId)) log else log.append(a),
    events' = events, nextEvent' = nextEvent, nextMsgId' = nextMsgId, owed' = owed,
    activeId' = activeId, standInNext' = standInNext, inFlight' = inFlight,
    settled' = settled, ended' = ended,
  }

  action replyStoredOrDelivered(a: Attempt): bool = all {
    inFlight.contains(a),
    log' = if (hasMsgId(a.msgId)) log else log.append(a),
    inFlight' = inFlight.exclude(Set(a)),
    settled' = settled.union(Set(a.copy)),
    events' = events, nextEvent' = nextEvent, nextMsgId' = nextMsgId, owed' = owed,
    activeId' = activeId, standInNext' = standInNext, ended' = ended,
  }

  /// unavailable, maybe_stored, or no answer keeps the same message id on retry; the service may
  /// already have stored it.
  action replyRetrySameID(a: Attempt, maybeStored: bool): bool = all {
    inFlight.contains(a),
    log' = if (maybeStored and not(hasMsgId(a.msgId))) log.append(a) else log,
    inFlight' = inFlight.exclude(Set(a)),
    events' = events, nextEvent' = nextEvent, nextMsgId' = nextMsgId, owed' = owed,
    activeId' = activeId, standInNext' = standInNext, settled' = settled, ended' = ended,
  }

  /// not_sent counts as no try and leaves the active message id untouched.
  action replyNotSent(a: Attempt): bool = all {
    inFlight.contains(a),
    inFlight' = inFlight.exclude(Set(a)),
    events' = events, nextEvent' = nextEvent, nextMsgId' = nextMsgId, owed' = owed,
    activeId' = activeId, standInNext' = standInNext, settled' = settled, ended' = ended, log' = log,
  }

  /// ended ends this attempt without another write; an earlier try may already be stored.
  action replyEnded(a: Attempt): bool = all {
    inFlight.contains(a),
    inFlight' = inFlight.exclude(Set(a)),
    ended' = ended.union(Set(a.copy)),
    events' = events, nextEvent' = nextEvent, nextMsgId' = nextMsgId, owed' = owed,
    activeId' = activeId, standInNext' = standInNext, settled' = settled, log' = log,
  }

  /// A retryable refusal (forbidden_caller, topic_not_in_project, or controller session_stopped)
  /// or a copy kept again allocates a fresh message id on the next try.
  action replyRetryNewID(a: Attempt): bool = all {
    inFlight.contains(a),
    inFlight' = inFlight.exclude(Set(a)),
    activeId' = activeId.keys().exclude(Set(a.copy)).mapBy(k => activeId.get(k)),
    events' = events, nextEvent' = nextEvent, nextMsgId' = nextMsgId, owed' = owed,
    standInNext' = standInNext, settled' = settled, ended' = ended, log' = log,
  }

  /// too_large retries once without payload under a fresh message id; a second too_large ends it.
  action replyTooLarge(a: Attempt): bool = all {
    inFlight.contains(a),
    inFlight' = inFlight.exclude(Set(a)),
    standInNext' = standInNext.union(Set(a.copy)),
    ended' = if (a.standIn) ended.union(Set(a.copy)) else ended,
    activeId' = if (a.standIn) activeId else activeId.keys().exclude(Set(a.copy)).mapBy(k => activeId.get(k)),
    events' = events, nextEvent' = nextEvent, nextMsgId' = nextMsgId, owed' = owed,
    settled' = settled, log' = log,
  }

  val once = log.indices().forall(i => log.indices().forall(j =>
    i != j implies log[i].copy != log[j].copy))

  val laneOrder = log.indices().forall(i => log.indices().forall(j =>
    i < j and log[i].copy.dest == log[j].copy.dest and
      events.get(log[i].copy.event).owner == events.get(log[j].copy.event).owner implies
      events.get(log[i].copy.event).seq < events.get(log[j].copy.event).seq))

  action step = {
    nondet e = 1.to(LIMIT).oneOf()
    nondet project = PROJECTS.oneOf()
    nondet role = ROLES.oneOf()
    nondet owner = OWNERS.oneOf()
    val dest = { project: project, role: role }
    any {
      commit(owner, dest),
      send(copyKey(e, dest)),
      all {
        inFlight != Set(),
        nondet a = inFlight.oneOf()
        any {
          store(a), replyStoredOrDelivered(a), replyRetrySameID(a, true), replyRetrySameID(a, false),
          replyNotSent(a), replyEnded(a), replyRetryNewID(a), replyTooLarge(a),
        }
      },
    }
  }
}

module publish_order_role_service_straight {
  import publish_order_role_service as M
  pure val dest = { project: "pA", role: "reviewer" }
  pure val copy = { event: 1, dest: dest }
  pure val original = { copy: copy, msgId: 1, standIn: false }
  var at: int
  action init = all { M::init, at' = 0 }
  action path =
    if (at == 0) M::commit("o1", dest)
    else if (at == 1) M::send(copy)
    else if (at == 2) M::store(original)
    else if (at == 3) M::replyRetryNewID(original)
    else if (at == 4) M::send(copy)
    else if (at == 5) M::replyStoredOrDelivered({ copy: copy, msgId: 2, standIn: false })
    else M::step
  action step = all { path, at' = at + 1 }
  val once = M::once
  val laneOrder = M::laneOrder
}
