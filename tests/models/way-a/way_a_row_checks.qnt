// -*- mode: Bluespec; -*-
// The search of model way-a-row in tests/models/manifest.json: where it starts, how it goes on, and what holds at each
// step.
module way_a_row_checks {
  import wayARow as m from "./way_a_row"
  action init: bool = m::rinit
  action step: bool = all { m::rs' = m::rs }
  val RowNoSilentLoss: bool = m::RowNoSilentLoss
  val RowNoFalseGap: bool = m::RowNoFalseGap
  val RowNoFalseSign: bool = m::RowNoFalseSign
}
