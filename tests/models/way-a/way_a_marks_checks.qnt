// -*- mode: Bluespec; -*-
// The search of model way-a-marks in tests/models/manifest.json: where it starts, how it goes on, and what holds at
// each step.
module way_a_marks_checks {
  import wayAMarks as m from "./way_a_marks"
  import wayAMarksSim as s from "./way_a_marks"
  action init: bool = s::init
  action step: bool = s::step
  val MarkedNotFrozenWithMail: bool = m::MarkedNotFrozenWithMail
  val MarkedWokenForMail: bool = m::MarkedWokenForMail
  val NothingMeansHandled: bool = m::NothingMeansHandled
}
