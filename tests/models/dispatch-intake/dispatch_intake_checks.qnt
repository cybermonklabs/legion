// -*- mode: Bluespec; -*-
/// The instances of dispatch_intake that the checks run. The ci depth keeps each planted fault's
/// counterexample in reach: three writes (a reopen under a closed parent needs them), one failed
/// handling, one consumer loss, one daemon restart (whose boot listing holds what it reads) and one
/// replay of a give-up, and no second copy or retention deletion. The deep depth adds a second
/// failed handling, a second copy of one event and one retention deletion.
module dispatch_intake_ci {
  import dispatch_intake(BUDGET = { writes: 3, copies: 0, failures: 1, drops: 1, expiries: 0, restarts: 1, replays: 1 })
    as M from "./dispatch_intake"
  action init = M::init
  action step = M::step
  val everyChangeReaches = M::everyChangeReaches
  val appliedOnce = M::appliedOnce
  observation reopenReached = M::reopenReached
  observation giveUpRepaired = M::giveUpRepaired
}

module dispatch_intake_deep {
  import dispatch_intake(BUDGET = { writes: 3, copies: 1, failures: 2, drops: 1, expiries: 1, restarts: 1, replays: 1 })
    as M from "./dispatch_intake"
  action init = M::init
  action step = M::step
  val everyChangeReaches = M::everyChangeReaches
  val appliedOnce = M::appliedOnce
  observation reopenReached = M::reopenReached
  observation giveUpRepaired = M::giveUpRepaired
}
