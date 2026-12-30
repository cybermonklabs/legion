// -*- mode: Bluespec; -*-
// The search of model way-a-privacy-found in tests/models/manifest.json: where it starts, how it goes on, and what
// holds at each step.
module way_a_privacy_found_checks {
  import wayA as m from "./way_a"
  action init: bool = m::initProfile("lateCopy")
  action step: bool = m::systemStep
  val LateCopySecrecy: bool = m::LateCopySecrecy
}
