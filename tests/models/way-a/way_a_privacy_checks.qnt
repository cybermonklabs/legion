// -*- mode: Bluespec; -*-
// The search of model way-a-privacy in tests/models/manifest.json: where it starts, how it goes on, and what holds at
// each step.
module way_a_privacy_checks {
  import wayA as m from "./way_a"
  action init: bool = nondet p = Set("lateCopy", "readPause").oneOf() m::initProfile(p)
  action step: bool = m::systemStep
  val LiveSecrecy: bool = m::LiveSecrecy
  val LateCopySecrecy: bool = m::LateCopySecrecy
}
