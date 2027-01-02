// -*- mode: Bluespec; -*-
// The search of model way-a-lost-repeats in tests/models/manifest.json: where it starts, how it goes on, and what holds
// at each step.
module way_a_lost_repeats_checks {
  import wayA as m from "./way_a"
  action init: bool = m::initProfile("tinyLost")
  action step: bool = m::systemStep
  val AtLeastOnce: bool = m::AtLeastOnce
  val GapEntryFirst: bool = m::GapEntryFirst
}
