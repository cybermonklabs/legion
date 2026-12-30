// -*- mode: Bluespec; -*-
// The search of model way-a-row-loss in tests/models/manifest.json: where it starts, how it goes on, and what holds at
// each step.
module way_a_row_loss_checks {
  import wayA as m from "./way_a"
  action init: bool = any { nondet p = Set("rowLoss", "rowLossZero", "rowAged", "rowAgedZero", "rowRenew",
    "rowAgedPub").oneOf() m::initRowLoss(p), nondet p = Set("rowBegan", "rowBeganLost", "rowRestored",
    "rowRestoredNew").oneOf() m::initBegan(p) }
  action step: bool = m::systemStep
  val LossTold: bool = m::LossTold
  val NoRepeat: bool = m::NoRepeat
  val ChainIntact: bool = m::ChainIntact
}
