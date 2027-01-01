// -*- mode: Bluespec; -*-
/// The instances of owed_start that the checks run. Each behaviour begins in one of three places. A
/// task claim alone and an architect alone meet pauses, restarts and (the task claim) a leave: each of
/// those acts on a claim whatever the others do, so a second claim would show nothing more. Three task
/// claims share a pod that has no slot for the next of them.
module owed_start_ci {
  import owed_start(STARTS = Set(
    { roles: Set("implementer"), owed: Set("implementer"), slots: Set("implementer"),
      budget: { works: 1, pauses: 2, restarts: 2, lostPods: 0, leaves: 1 } },
    { roles: Set("architect"), owed: Set("architect"), slots: Set("architect"),
      budget: { works: 1, pauses: 2, restarts: 2, lostPods: 0, leaves: 0 } },
    { roles: Set("planner", "implementer", "reviewer"), owed: Set("planner"), slots: Set(),
      budget: { works: 2, pauses: 0, restarts: 0, lostPods: 1, leaves: 0 } }
  )) as M from "./owed_start"
  action init = M::init
  action step = M::step
  val owedStartHasAWaker = M::owedStartHasAWaker
  val oneDebtGivesOneStart = M::oneDebtGivesOneStart
  temporal owedStartComes = M::owedStartComes
}

module owed_start_deep {
  import owed_start(STARTS = Set(
    { roles: Set("implementer"), owed: Set("implementer"), slots: Set("implementer"),
      budget: { works: 2, pauses: 2, restarts: 2, lostPods: 0, leaves: 2 } },
    { roles: Set("architect"), owed: Set("architect"), slots: Set("architect"),
      budget: { works: 2, pauses: 2, restarts: 3, lostPods: 0, leaves: 0 } },
    { roles: Set("planner", "implementer", "reviewer"), owed: Set("planner"), slots: Set(),
      budget: { works: 3, pauses: 1, restarts: 0, lostPods: 2, leaves: 0 } }
  )) as M from "./owed_start"
  action init = M::init
  action step = M::step
  val owedStartHasAWaker = M::owedStartHasAWaker
  val oneDebtGivesOneStart = M::oneDebtGivesOneStart
  temporal owedStartComes = M::owedStartComes
}
