// -*- mode: Bluespec; -*-
// The search of model way-a-private-wait in tests/models/manifest.json: where it starts, how it goes on, and what holds
// at each step.
module way_a_private_wait_checks {
  import wayAWritten as m from "./way_a_written"
  import wayAWrittenHangsSim as s from "./way_a_written"
  action init: bool = s::init
  action step: bool = s::step
  val WrittenSecrecy: bool = m::WrittenSecrecy
}
