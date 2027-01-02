// -*- mode: Bluespec; -*-
// The search of model way-a-loss in tests/models/manifest.json: where it starts, how it goes on, and what holds at each
// step.
module way_a_loss_checks {
  import wayALoss as m from "./way_a_loss"
  import wayALossSim as s from "./way_a_loss"
  action init: bool = s::init
  action step: bool = s::step
  val AtLeastOnceL: bool = m::AtLeastOnceL
  val NumberNeverLowered: bool = m::NumberNeverLowered
  val ChainIntactL: bool = m::ChainIntactL
}
