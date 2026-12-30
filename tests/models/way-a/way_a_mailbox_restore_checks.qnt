// -*- mode: Bluespec; -*-
// The search of model way-a-mailbox-restore in tests/models/manifest.json: where it starts, how it goes on, and what
// holds at each step.
module way_a_mailbox_restore_checks {
  import wayA as m from "./way_a"
  action init: bool = m::initProfile("mboxRestore")
  action step: bool = m::systemStep
  val AtLeastOnce: bool = m::AtLeastOnce
  val NumberCurrent: bool = m::NumberCurrent
}
