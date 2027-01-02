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
/// A receipt, a refusal or the pass may have one end under way, for a message whose copy is stored and has no
/// end, so that each end is decided often: DECIDE is its next write. The session of a receipt is the holder.
/// Half the starts aim at a repeat that is decided anew: the holder runs with no mark and gave nothing back,
/// each message has a confirmed copy that the other session read, and that session is the only reader.
module role_service_replay {
  import role_service(BUDGETS = Set()) as M from "./role_service"
  action init = {
    nondet aimed = Set(false, true).oneOf()
    nondet drawn = Set("none", "gap", "released", "held").oneOf()
    nondet by = M::SESSIONS.oneOf()
    nondet other = M::SESSIONS.exclude(Set(by)).oneOf()
    val kind = if (aimed) "held" else drawn
    nondet drawnBack = Set(false, true).oneOf()
    val back = drawnBack and not(aimed)
    nondet keyed = Set(M::NOBODY, "a", "b").oneOf()
    nondet keyEpoch = Set(2, 3).oneOf()
    nondet drawnMarks = M::SESSIONS.setOfMaps(Set(0, 1, 2)).oneOf()
    val marks = M::SESSIONS.mapBy(s => if (aimed and s == by) 0 else drawnMarks.get(s))
    nondet copies = M::MESSAGES.setOfMaps(Set(false, true)).oneOf()
    nondet numbers = M::MESSAGES.setOfMaps(Set(1, 2)).oneOf()
    nondet outcomes = M::MESSAGES.setOfMaps(Set("none", "stored", "refused")).oneOf()
    nondet drawnEnds = M::MESSAGES.setOfMaps(Set(M::NO_END, "confirmed", "expired", "recipient_refused")).oneOf()
    val ends = M::MESSAGES.mapBy(m => if (aimed) "confirmed" else drawnEnds.get(m))
    nondet endsOf = M::MESSAGES.setOfMaps(Set(1, 2)).oneOf()
    nondet drawnReadBy = M::MESSAGES.setOfMaps(Set(M::NOBODY, "a", "b")).oneOf()
    nondet readAt = M::MESSAGES.setOfMaps(Set(1, 2, 3)).oneOf()
    nondet drawnReaders = M::MESSAGES.setOfMaps(Set(Set(), Set("a"), Set("b"), Set("a", "b"))).oneOf()
    val readBy = M::MESSAGES.mapBy(m => if (aimed) other else drawnReadBy.get(m))
    val readers = M::MESSAGES.mapBy(m => if (aimed) drawnReaders.get(m).intersect(Set(other)) else drawnReaders.get(m))
    nondet drawnDeciding = Set(M::NO_END, "confirmed", "expired", "recipient_refused").oneOf()
    val deciding = if (aimed) M::NO_END else drawnDeciding
    nondet decidingOf = M::MESSAGES.oneOf()
    val holder = if (kind == "held") by else M::NOBODY
    val reader = if (deciding == "confirmed") by else M::NOBODY
    val under = {
      of: decidingOf, number: numbers.get(decidingOf), mark: 0, todo: [M::DECIDE], late: false, end: deciding,
      twin: false, by: reader, at: if (reader == M::NOBODY) 0 else 3,
    }
    M::startWith({
      budget: { messages: M::MESSAGES, sends: 9, holders: 9, suspends: 9, losses: 9 },
      lease: {
        kind: kind, holder: holder, handedBack: kind == "held" and back,
        epoch: if (Set("released", "held").contains(kind)) 3 else 0,
      },
      key: if (keyed == M::NOBODY) M::NO_KEY else { session: keyed, epoch: keyEpoch, mark: 1, crossed: false },
      mail: M::MESSAGES.mapBy(m =>
        val open = deciding != M::NO_END and m == decidingOf
        val ended = ends.get(m) != M::NO_END and not(open)
        val stored = copies.get(m) or open
        val read = ended and ends.get(m) == "confirmed" and readBy.get(m) != M::NOBODY
        {
          copy: stored, stored: numbers.get(m), outcome: if (ended) "stored" else outcomes.get(m),
          end: if (ended) ends.get(m) else M::NO_END, endOf: if (ended) endsOf.get(m) else 0,
          fate: "waits", received: if (stored) 0 else numbers.get(m), told: M::NO_END,
          readBy: if (read) readBy.get(m) else M::NOBODY, readAt: if (read) readAt.get(m) else 0,
          readers: readers.get(m), anewFor: M::NOBODY,
        }),
      suspended: M::SESSIONS.mapBy(s => { mark: marks.get(s), runs: true, kept: false }),
      epochs: [1, 2, 3], owner: holder, harm: Set(),
      sends: 0, suspends: 2, losses: 0,
    }, if (deciding == M::NO_END) Set() else Set(under))
  }
  action step = M::step
}
