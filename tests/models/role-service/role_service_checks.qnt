// -*- mode: Bluespec; -*-
/// The instances of role_service that the deep depth and the replay check. The deep depth samples a
/// setting that holds those of role_service_ci.qnt all at once. The ci depth loads role_service_ci.qnt
/// alone, so that its checks do not load these instances too.
module role_service_deep {
  import role_service(BUDGETS = Set(
    { messages: Set("from a session", "from a daemon"), sends: 4, holders: 5, suspends: 2, losses: 2 },
  )) as M from "./role_service"
  action init = M::init
  action step = M::step
  val noMessageEndsUntold = M::noMessageEndsUntold
  val theFirstEndDecides = M::theFirstEndDecides
  val noEffectOfAFormerHolder = M::noEffectOfAFormerHolder
  val noActOfAFormerHolder = M::noActOfAFormerHolder
  val noSuspendedRoleLost = M::noSuspendedRoleLost
  val noSecondCopyForAReader = M::noSecondCopyForAReader
  val noAgentShutOut = M::noAgentShutOut
  observation delivered = M::delivered
  observation endedByAge = M::endedByAge
  observation keptThroughALoss = M::keptThroughALoss
  observation changedHands = M::changedHands
}

/// The traces of the replay. It compares single decisions, so they are short and start in any mix of a
/// lease, a key, marks and messages, also in one that no order of events leads to. A message may start
/// with an end of either kind for its first or second copy, and with either of them stored. An end
/// "confirmed" names the session that read the copy, or none, and the sessions that read a copy before may
/// name either session, also where the message has no outcome, as after a new copy was named and not stored.
module role_service_replay {
  import role_service(BUDGETS = Set()) as M from "./role_service"
  action init = {
    nondet kind = Set("none", "gap", "released", "held").oneOf()
    nondet by = M::SESSIONS.oneOf()
    nondet back = Set(false, true).oneOf()
    nondet keyed = Set(M::NOBODY, "a", "b").oneOf()
    nondet keyEpoch = Set(2, 3).oneOf()
    nondet marks = M::SESSIONS.setOfMaps(Set(0, 1, 2)).oneOf()
    nondet copies = M::MESSAGES.setOfMaps(Set(false, true)).oneOf()
    nondet numbers = M::MESSAGES.setOfMaps(Set(1, 2)).oneOf()
    nondet outcomes = M::MESSAGES.setOfMaps(Set("none", "stored", "refused")).oneOf()
    nondet ends = M::MESSAGES.setOfMaps(Set(M::NO_END, "confirmed", "expired", "recipient_refused")).oneOf()
    nondet endsOf = M::MESSAGES.setOfMaps(Set(1, 2)).oneOf()
    nondet readBy = M::MESSAGES.setOfMaps(Set(M::NOBODY, "a", "b")).oneOf()
    nondet readAt = M::MESSAGES.setOfMaps(Set(1, 2, 3)).oneOf()
    nondet readers = M::MESSAGES.setOfMaps(Set(Set(), Set("a"), Set("b"), Set("a", "b"))).oneOf()
    val holder = if (kind == "held") by else M::NOBODY
    M::startFrom({
      budget: { messages: M::MESSAGES, sends: 9, holders: 9, suspends: 9, losses: 9 },
      lease: {
        kind: kind, holder: holder, handedBack: kind == "held" and back,
        epoch: if (Set("released", "held").contains(kind)) 3 else 0,
      },
      key: if (keyed == M::NOBODY) M::NO_KEY else { session: keyed, epoch: keyEpoch, mark: 1, crossed: false },
      mail: M::MESSAGES.mapBy(m =>
        val ended = ends.get(m) != M::NO_END
        val read = ends.get(m) == "confirmed" and readBy.get(m) != M::NOBODY
        {
          copy: copies.get(m), stored: numbers.get(m), outcome: if (ended) "stored" else outcomes.get(m),
          end: ends.get(m), endOf: if (ended) endsOf.get(m) else 0,
          fate: "waits", received: if (copies.get(m)) 0 else numbers.get(m), told: M::NO_END,
          readBy: if (read) readBy.get(m) else M::NOBODY, readAt: if (read) readAt.get(m) else 0,
          readers: readers.get(m), anewFor: M::NOBODY,
        }),
      suspended: M::SESSIONS.mapBy(s => { mark: marks.get(s), runs: true, kept: false }),
      epochs: [1, 2, 3], owner: holder, harm: Set(),
      sends: 0, suspends: 2, losses: 0,
    })
  }
  action step = M::step
}
