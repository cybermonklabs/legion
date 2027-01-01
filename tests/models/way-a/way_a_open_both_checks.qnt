// -*- mode: Bluespec; -*-
// The search of each model way-a-open-both-<number> in tests/models/manifest.json: where it starts, how it goes on, and
// what holds at each step.
module way_a_open_both_checks {
  import wayAOpenBoth as m from "./way_a_open_both"
  import wayAOpenBothSim as s from "./way_a_open_both"
  action init: bool = s::init
  action step: bool = s::step
  val NoStranded: bool = m::NoStranded
  val BothOnlyOpen: bool = m::BothOnlyOpen
  val ConfirmedShown: bool = m::ConfirmedShown
  val NamedSessionRule: bool = m::NamedSessionRule
}
