// -*- mode: Bluespec; -*-
// The search of model way-a-sign in tests/models/manifest.json: where it starts, how it goes on, and what holds at each
// step.
module way_a_sign_checks {
  import wayA as m from "./way_a"
  action init: bool = m::initProfile("logCut")
  action step: bool = m::systemStep
  val LostEndSigned: bool = m::LostEndSigned
  val SignOnlyAfterLoss: bool = m::SignOnlyAfterLoss
  val GapNotForLoss: bool = m::GapNotForLoss
}
