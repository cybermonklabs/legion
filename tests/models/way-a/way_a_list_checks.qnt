// -*- mode: Bluespec; -*-
// The search of each model way-a-list-<number> in tests/models/manifest.json: where it starts, how it goes on, and what
// holds at each step.
module way_a_list_checks {
  import wayAOpenBoth as m from "./way_a_open_both"
  import wayAPlDSim as s from "./way_a_open_both"
  action init: bool = s::init
  action step: bool = s::step
  val VP1R: bool = m::VP1R
  val VP2R: bool = m::VP2R
  val VP3L: bool = m::VP3L
  val LateWriteRepaired: bool = m::LateWriteRepaired
  val ResignedLookKeptL: bool = m::ResignedLookKeptL
  val NoTakeLive: bool = m::NoTakeLive
  val NoStrandedL: bool = m::NoStrandedL
  val LateLookOpen: bool = m::LateLookOpen
  val LateLeadsLive: bool = m::LateLeadsLive
  val FiveComes: bool = m::FiveComes
}
