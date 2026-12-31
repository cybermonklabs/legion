// -*- mode: Bluespec; -*-
// The search of each model way-a-held-<number> in tests/models/manifest.json: where it starts, how it goes on, and what
// holds at each step.
module way_a_held_checks {
  import wayAOpenBoth as m from "./way_a_open_both"
  import wayAPmhSim as s from "./way_a_open_both"
  action init: bool = s::init
  action step: bool = s::step
  val VP1R: bool = m::VP1R
  val VP2R: bool = m::VP2R
  val VP3: bool = m::VP3
  val LateWriteRepaired: bool = m::LateWriteRepaired
  val ResignedLookKept: bool = m::ResignedLookKept
  val NoTakeLive: bool = m::NoTakeLive
}
