// -*- mode: Bluespec; -*-
// The search of each model way-a-way-back-<number> in tests/models/manifest.json: where it starts, how it goes on, and
// what holds at each step.
module way_a_way_back_checks {
  import wayAWayBack as m from "./way_a_way_back"
  import wayAWayBackSim as s from "./way_a_way_back"
  action init: bool = s::init
  action step: bool = s::step
  val NoTwoAgents: bool = m::NoTwoAgents
  val WordCovers: bool = m::WordCovers
  val AfterEndOwn: bool = m::AfterEndOwn
  val AfterEndReachable: bool = m::AfterEndReachable
}
