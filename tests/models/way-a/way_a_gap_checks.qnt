// -*- mode: Bluespec; -*-
// The search of model way-a-gap in tests/models/manifest.json: where it starts, how it goes on, and what holds at each
// step.
module way_a_gap_checks {
  import wayA as m from "./way_a"
  action init: bool = nondet p = Set("agedOut", "listEnds").oneOf() m::initProfile(p)
  action step: bool = m::systemStep
  val AtLeastOnce: bool = m::AtLeastOnce
  val SignOnlyAfterLoss: bool = m::SignOnlyAfterLoss
  val GapEntryFirst: bool = m::GapEntryFirst
  val ServiceGapFirst: bool = m::ServiceGapFirst
  val RecordKeepsGap: bool = m::RecordKeepsGap
  val GapOnce: bool = m::GapOnce
  val GapNotForLoss: bool = m::GapNotForLoss
  val LossTold: bool = m::LossTold
}
