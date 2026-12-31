// -*- mode: Bluespec; -*-
// The search of model way-a-paths-faults in tests/models/manifest.json: where it starts, how it goes on, and what holds
// at each step.
module way_a_paths_faults_checks {
  import wayAPaths as m from "./way_a_paths"
  import wayAPathsSim as s from "./way_a_paths"
  action init: bool = s::init
  action step: bool = s::step
  val AtLeastOnceP: bool = m::AtLeastOnceP
  val DirectMailPrivate: bool = m::DirectMailPrivate
}
