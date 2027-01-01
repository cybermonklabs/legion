// -*- mode: Bluespec; -*-
// The search of model way-a-names in tests/models/manifest.json: where it starts, how it goes on, and what holds at
// each step.
module way_a_names_checks {
  import wayANames as m from "./way_a_names"
  action init: bool = all { m::r1init, m::r2init }
  action step: bool = all { m::r1s' = m::r1s, m::r2s' = m::r2s }
  val OnePath: bool = m::OnePath
  val DeliveredR1: bool = m::DeliveredR1
  val InheritedMailRead: bool = m::InheritedMailRead
}
