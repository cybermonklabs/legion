// -*- mode: Bluespec; -*-
/// The instances of role_service that the checks run. The ci depth visits every state of two small
/// settings: two messages and two holders, and one message and three holders. The deep depth samples a
/// setting that holds them all.
module role_service_ci {
  import role_service(BUDGETS = Set(
    { messages: Set("from a session", "from a daemon"), sends: 2, holders: 2, losses: 1 },
    { messages: Set("from a session"), sends: 1, holders: 3, losses: 1 },
  )) as M from "./role_service"
  action init = M::init
  action step = M::step
  val view = M::view
  val noMessageEndsUntold = M::noMessageEndsUntold
  val noEffectOfAFormerHolder = M::noEffectOfAFormerHolder
  val noActOfAFormerHolder = M::noActOfAFormerHolder
  val noAgentShutOut = M::noAgentShutOut
  observation delivered = M::delivered
  observation endedByAge = M::endedByAge
  observation changedHands = M::changedHands
}

module role_service_deep {
  import role_service(BUDGETS = Set(
    { messages: Set("from a session", "from a daemon"), sends: 4, holders: 5, losses: 2 },
  )) as M from "./role_service"
  action init = M::init
  action step = M::step
  val noMessageEndsUntold = M::noMessageEndsUntold
  val noEffectOfAFormerHolder = M::noEffectOfAFormerHolder
  val noActOfAFormerHolder = M::noActOfAFormerHolder
  val noAgentShutOut = M::noAgentShutOut
  observation delivered = M::delivered
  observation endedByAge = M::endedByAge
  observation changedHands = M::changedHands
}

/// The traces of the replay. It compares single decisions, so they are short and start in any mix of a
/// lease and messages, also in one that no order of events leads to.
module role_service_replay {
  import role_service(BUDGETS = Set()) as M from "./role_service"
  action init = {
    nondet kind = Set("none", "gap", "released", "held").oneOf()
    nondet by = M::SESSIONS.oneOf()
    nondet back = Set(false, true).oneOf()
    nondet copies = M::MESSAGES.setOfMaps(Set(false, true)).oneOf()
    nondet outcomes = M::MESSAGES.setOfMaps(Set("none", "stored", "refused", "ended")).oneOf()
    val holder = if (kind == "held") by else M::NOBODY
    M::startFrom({
      budget: { messages: M::MESSAGES, sends: 9, holders: 9, losses: 9 },
      lease: {
        kind: kind, holder: holder, handedBack: kind == "held" and back,
        epoch: if (Set("released", "held").contains(kind)) 3 else 0,
      },
      mail: M::MESSAGES.mapBy(m =>
        { copy: copies.get(m), stored: 1, outcome: outcomes.get(m), fate: if (copies.get(m)) "waits" else "received" }),
      epochs: [1, 2, 3], owner: holder, formerActed: false,
      sends: 0, losses: 0,
    })
  }
  action step = M::step
}
