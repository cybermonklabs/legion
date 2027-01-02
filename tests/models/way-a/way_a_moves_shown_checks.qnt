// -*- mode: Bluespec; -*-
// The search of each model way-a-moves-shown-<number> in tests/models/manifest.json: where it starts, how it goes on,
// and what holds at each step.
module way_a_moves_shown_checks {
  import wayAMoves as m from "./way_a_moves"
  action init: bool = m::vinit
  action step: bool = all { m::v' = m::v }
  val VAllShown: bool = m::VAllShown
  val VOrder: bool = m::VOrder
}
