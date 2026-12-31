// -*- mode: Bluespec; -*-
// The search of model way-a-held-found in tests/models/manifest.json: where it starts, how it goes on, and what holds
// at each step.
module way_a_held_found_checks {
  import wayAOpenBoth as m from "./way_a_open_both"
  action init: bool = m::oinitHeldD
  action step: bool = m::ostep
  val VP1R: bool = m::VP1R
}
