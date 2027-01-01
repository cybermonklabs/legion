// -*- mode: Bluespec; -*-
// The search of model way-a-quiet-log in tests/models/manifest.json: where it starts, how it goes on, and what holds at
// each step.
module way_a_quiet_log_checks {
  import wayA as m from "./way_a"
  action init: bool = m::initProfile("tinyQuiet")
  action step: bool = m::systemStep
  val AtLeastOnce: bool = m::AtLeastOnce
  val GapNotForLoss: bool = m::GapNotForLoss
}
