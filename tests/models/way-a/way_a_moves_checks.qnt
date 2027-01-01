// -*- mode: Bluespec; -*-
// The search of each model way-a-moves-<number> in tests/models/manifest.json: where it starts, how it goes on, and
// what holds at each step.
module way_a_moves_checks {
  import wayAMoves as m from "./way_a_moves"
  import wayAMovesTlc as s from "./way_a_moves"
  action init: bool = s::init
  action step: bool = s::step
  val MovedStandingCopied: bool = m::MovedStandingCopied
  val MovedNoSilentLoss: bool = m::MovedNoSilentLoss
  val NoEarlyFollowMail: bool = m::NoEarlyFollowMail
  val TopicStaysEnded: bool = m::TopicStaysEnded
  val MovedNoUnaskedCopy: bool = m::MovedNoUnaskedCopy
  val MovedNoRepeat: bool = m::MovedNoRepeat
}
