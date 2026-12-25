// -*- mode: Bluespec; -*-
/// The instances of task_pool the checks run: every rule (task_pool_all) and one mutant per rule.

/// Every rule in force.
module task_pool_all {
  import task_pool(RULES = Set("ONEWORKER", "TURN", "ORDERED", "OLDEST")) as M from "./task_pool"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val servedWitness = M::servedWitness
}

/// Mutant: two workers can run one issue at once.
module task_pool_no_oneworker {
  import task_pool(RULES = Set("TURN", "ORDERED", "OLDEST")) as M from "./task_pool"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val servedWitness = M::servedWitness
}

/// Mutant: a worker stays with the issue it ran last while that issue has runs waiting.
module task_pool_no_turn {
  import task_pool(RULES = Set("ONEWORKER", "ORDERED", "OLDEST")) as M from "./task_pool"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val servedWitness = M::servedWitness
}

/// Mutant: the workers race for issues; any waiting run can start.
module task_pool_no_ordered {
  import task_pool(RULES = Set("ONEWORKER", "TURN", "OLDEST")) as M from "./task_pool"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val servedWitness = M::servedWitness
}

/// Mutant: rank orders the worker queue; the highest-ranked issue's run starts first.
module task_pool_no_oldest {
  import task_pool(RULES = Set("ONEWORKER", "TURN", "ORDERED")) as M from "./task_pool"
  action init = M::init
  action step = M::step
  val p1 = M::p1
  val p2 = M::p2
  val servedWitness = M::servedWitness
}
