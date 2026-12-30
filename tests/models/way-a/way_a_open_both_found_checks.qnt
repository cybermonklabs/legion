// -*- mode: Bluespec; -*-
// The search of model way-a-open-both-found in tests/models/manifest.json: where it starts, how it goes on, and what
// holds at each step.
module way_a_open_both_found_checks {
  import wayAOpenBoth as m from "./way_a_open_both"
  action init: bool = m::oinit
  action step: bool = m::ostep
  val NoStranded: bool = m::NoStranded
}
