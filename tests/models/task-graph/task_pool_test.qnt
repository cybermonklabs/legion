// -*- mode: Bluespec; -*-
/// Scripted runs of task_pool: each rule's break with the rule left out, and the same runs with every rule.

module task_pool_test_all {
  import task_pool(RULES = Set("ONEWORKER", "TURN", "ORDERED", "OLDEST")) as M from "./task_pool"

  run busyIssuesDoNotStarveRTest =
    M::init
    .then(M::startAs(0, "P"))
    .then(M::startAs(1, "Q"))
    .then(M::arriveAs("P"))
    .then(M::arriveAs("Q"))
    .then(M::finishAs(0))
    .then(M::startAs(0, "R"))
    .expect(M::s.running.get(0).issue == "R" and M::p1 and M::p2)

  run busyIssueCannotStayOnWorkerTest =
    M::init
    .then(M::startAs(0, "P"))
    .then(M::startAs(1, "Q"))
    .then(M::arriveAs("P"))
    .then(M::arriveAs("Q"))
    .then(M::finishAs(0))
    .expect(M::pickFor(M::s, 0, "P").id < 0 and M::p2)

  run secondRunOfBusyIssueWaitsTest =
    M::init
    .then(M::startAs(0, "P"))
    .then(M::startAs(1, "Q"))
    .then(M::arriveAs("P"))
    .then(M::finishAs(1))
    .then(M::startAs(1, "R"))
    .then(M::finishAs(1))
    .expect(M::pickFor(M::s, 1, "P").id < 0 and M::p1 and M::p2)
}

module task_pool_test_no_turn {
  import task_pool(RULES = Set("ONEWORKER", "ORDERED", "OLDEST")) as M from "./task_pool"

  run workerStaysWithBusyIssueTest =
    M::init
    .then(M::startAs(0, "P"))
    .then(M::startAs(1, "Q"))
    .then(M::arriveAs("P"))
    .then(M::arriveAs("Q"))
    .then(M::finishAs(0))
    .then(M::startAs(0, "P"))
    .expect(M::s.running.get(0).issue == "P" and M::pickFor(M::s, 0, "R").id < 0 and not(M::p2))
}

module task_pool_test_no_ordered {
  import task_pool(RULES = Set("ONEWORKER", "TURN", "OLDEST")) as M from "./task_pool"

  run workerTakesNewestRunTest =
    M::init
    .then(M::startAs(0, "P"))
    .then(M::startAs(1, "Q"))
    .then(M::arriveAs("P"))
    .then(M::arriveAs("Q"))
    .then(M::finishAs(0))
    .then(M::startAs(0, "P"))
    .expect(M::s.running.get(0).issue == "P" and not(M::p2))
}

module task_pool_test_no_oldest {
  import task_pool(RULES = Set("ONEWORKER", "TURN", "ORDERED")) as M from "./task_pool"

  run rankStarvesLowerIssueTest =
    M::init
    .then(M::startAs(0, "P"))
    .then(M::startAs(1, "Q"))
    .then(M::arriveAs("P"))
    .then(M::arriveAs("Q"))
    .then(M::finishAs(0))
    .then(M::startAs(0, "P"))
    .expect(M::s.running.get(0).issue == "P" and M::pickFor(M::s, 0, "R").id < 0 and not(M::p2))
}

module task_pool_test_no_oneworker {
  import task_pool(RULES = Set("TURN", "ORDERED", "OLDEST")) as M from "./task_pool"

  run twoWorkersOnOneIssueTest =
    M::init
    .then(M::startAs(0, "P"))
    .then(M::startAs(1, "Q"))
    .then(M::arriveAs("P"))
    .then(M::finishAs(1))
    .then(M::startAs(1, "R"))
    .then(M::finishAs(1))
    .then(M::startAs(1, "P"))
    .expect(M::s.running.get(0).issue == "P" and M::s.running.get(1).issue == "P" and not(M::p1))
}
