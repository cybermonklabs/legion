// -*- mode: Bluespec; -*-
/// The instance of role_service that the ci depth checks. It visits every state of three small settings:
/// a daemon's message sent twice and no suspension, a session's message and a suspension with no lost
/// store, and a third holder with a suspension and no message. This file holds no other instance, so each
/// check at ci loads only this one. role_service_checks.qnt holds the instances of deep and of the replay.
module role_service_ci {
  import role_service(BUDGETS = Set(
    { messages: Set("from a daemon"), sends: 2, holders: 2, suspends: 0, losses: 1 },
    { messages: Set("from a session"), sends: 1, holders: 2, suspends: 1, losses: 0 },
    { messages: Set(), sends: 0, holders: 3, suspends: 1, losses: 1 },
  )) as M from "./role_service"
  action init = M::init
  action step = M::step
  val view = M::view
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
