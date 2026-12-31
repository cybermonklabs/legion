// -*- mode: Bluespec; -*-
// The search of each model way-a-variant-<number> in tests/models/manifest.json: where it starts, how it goes on, and
// what holds at each step.
module way_a_variant_checks {
  import wayAOpenBoth as m from "./way_a_open_both"
  import wayAPmSim as s from "./way_a_open_both"
  action init: bool = s::init
  action step: bool = s::step
  val VP1: bool = m::VP1
  val VP2: bool = m::VP2
  val VP3: bool = m::VP3
}
