// -*- mode: Bluespec; -*-
// The search of model way-a-lost-records in tests/models/manifest.json: where it starts, how it goes on, and what holds
// at each step.
module way_a_lost_records_checks {
  import wayA as m from "./way_a"
  action init: bool = m::initProfile("tinyLoss")
  action step: bool = m::systemStep
  val AtLeastOnce: bool = m::AtLeastOnce
  val RecordKeepsGap: bool = m::RecordKeepsGap
}
