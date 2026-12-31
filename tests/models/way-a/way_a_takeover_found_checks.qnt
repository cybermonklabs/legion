// -*- mode: Bluespec; -*-
// The search of model way-a-takeover-found in tests/models/manifest.json: where it starts, how it goes on, and what
// holds at each step.
module way_a_takeover_found_checks {
  import wayA as m from "./way_a"
  action init: bool = m::initProfile("leaderLag")
  action step: bool = m::systemStep
  val NoRepeat: bool = m::NoRepeat
  val ChainIntact: bool = m::ChainIntact
  val WalkBackComplete: bool = m::WalkBackComplete
}
