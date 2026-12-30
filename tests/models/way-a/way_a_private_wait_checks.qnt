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

// The same start with the steps that TLC searches whole, at the deep depth.
module way_a_private_wait_tlc {
  import wayAWritten.* from "./way_a_written"
  action init: bool = winitRule("threeHangs", true)
  action step: bool = wstepHangsTlc
}
