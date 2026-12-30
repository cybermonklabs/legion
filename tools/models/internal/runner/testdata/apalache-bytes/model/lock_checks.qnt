// -*- mode: Bluespec; -*-
/// The instances of lock that the runner's Apalache byte comparison transpiles: lock_ci for
/// the hold, lock_ci_liveness, the temporal module, for the temporal property.
module lock_ci {
  import lock(PROCS = Set("a", "b")) as M from "./lock"
  action init = M::init
  action step = M::step
  val mutex = M::mutex
}

module lock_ci_liveness {
  import lock(PROCS = Set("a")) as M from "./lock"
  action init = M::init
  action step = M::step
  temporal released = M::released
}
