// -*- mode: Bluespec; -*-
/// Scripted runs: for each rule whose property random simulation did not break at the checks'
/// bounds, the run that breaks it with the rule left out, and the same run with every rule in force
/// stopped by that rule or ending with the property holding.

module task_graph_test_no_r4 {
  import task_graph(RULES = Set("R1", "R2", "R3", "R5", "R6", "R7", "MC"), MAX_FAULTS = 3) as M from "./task_graph"

  run voidedPassStallsTest =
    M::init
    .then(M::mv("save", "A"))
    .then(M::mv("launch", "A"))
    .then(M::mv("save", "B"))
    .then(M::mv("launch", "B"))
    .then(M::mv("pass", "A"))
    .then(M::mv("pass", "B"))
    .then(M::mv("save", "J"))
    .then(M::mv("launch", "J"))
    .then(M::mv("pass", "J"))
    .then(M::mv("save", "T"))
    .then(M::mv("launch", "T"))
    .then(M::mv("save", "R"))
    .then(M::mv("launch", "R"))
    .then(M::mv("pass", "T"))
    .then(M::mv("pass", "R"))
    .then(M::voidAs("T"))
    .then(M::mv("save", "M"))
    .then(M::mv("launch", "M"))
    .then(M::mv("pass", "M"))
    .expect(M::p2 and not(M::s.merged) and not(M::p3))
}

module task_graph_test_no_r6 {
  import task_graph(RULES = Set("R1", "R2", "R3", "R4", "R5", "R7", "MC"), MAX_FAULTS = 3) as M from "./task_graph"

  run stalePassMergesTest =
    M::init
    .then(M::mv("save", "A"))
    .then(M::mv("launch", "A"))
    .then(M::mv("save", "B"))
    .then(M::mv("launch", "B"))
    .then(M::mv("pass", "A"))
    .then(M::mv("pass", "B"))
    .then(M::mv("save", "J"))
    .then(M::mv("launch", "J"))
    .then(M::mv("pass", "J"))
    .then(M::mv("save", "T"))
    .then(M::mv("launch", "T"))
    .then(M::mv("save", "R"))
    .then(M::mv("launch", "R"))
    .then(M::mv("pass", "T"))
    .then(M::failAs("R", Set("A")))
    .then(M::mv("settle", "R"))
    .then(M::mv("advance", "R"))
    .then(M::mv("save", "A"))
    .then(M::mv("launch", "A"))
    .then(M::mv("pass", "A"))
    .then(M::mv("advance", "J"))
    .then(M::mv("save", "J"))
    .then(M::mv("launch", "J"))
    .then(M::mv("pass", "J"))
    .then(M::mv("save", "R"))
    .then(M::mv("launch", "R"))
    .then(M::mv("pass", "R"))
    .then(M::mv("save", "M"))
    .then(M::mv("launch", "M"))
    .then(M::mv("pass", "M"))
    .expect(not(M::p2))
}

module task_graph_test_no_r1 {
  import task_graph(RULES = Set("R2", "R3", "R4", "R5", "R6", "R7", "MC"), MAX_FAULTS = 3) as M from "./task_graph"

  run lateReportHidesCurrentTest =
    M::init
    .then(M::mv("save", "A"))
    .then(M::mv("launch", "A"))
    .then(M::mv("save", "B"))
    .then(M::mv("launch", "B"))
    .then(M::mv("pass", "A"))
    .then(M::mv("pass", "B"))
    .then(M::mv("save", "J"))
    .then(M::mv("launch", "J"))
    .then(M::mv("pass", "J"))
    .then(M::mv("save", "T"))
    .then(M::mv("launch", "T"))
    .then(M::mv("save", "R"))
    .then(M::mv("launch", "R"))
    .then(M::mv("pass", "T"))
    .then(M::mv("pass", "R"))
    .then(M::voidAs("T"))
    .then(M::mv("advance", "T"))
    .then(M::mv("save", "T"))
    .then(M::mv("launch", "T"))
    .then(M::mv("pass", "T"))
    .then(M::redeliverAs("T"))
    .expect(not(M::p4))
}

module task_graph_test_no_r3 {
  import task_graph(RULES = Set("R1", "R2", "R4", "R5", "R6", "R7", "MC"), MAX_FAULTS = 3) as M from "./task_graph"

  run secondFailureLostTest =
    M::init
    .then(M::mv("save", "A"))
    .then(M::mv("launch", "A"))
    .then(M::mv("save", "B"))
    .then(M::mv("launch", "B"))
    .then(M::mv("pass", "A"))
    .then(M::mv("pass", "B"))
    .then(M::mv("save", "J"))
    .then(M::mv("launch", "J"))
    .then(M::mv("pass", "J"))
    .then(M::mv("save", "T"))
    .then(M::mv("launch", "T"))
    .then(M::mv("save", "R"))
    .then(M::mv("launch", "R"))
    .then(M::failAs("T", Set("A")))
    .then(M::mv("settle", "T"))
    .then(M::failAs("R", Set("A")))
    .then(M::mv("settle", "R"))
    .expect(not(M::p4))
}

module task_graph_test_all {
  import task_graph(RULES = Set("R1", "R2", "R3", "R4", "R5", "R6", "R7", "MC"), MAX_FAULTS = 3) as M from "./task_graph"

  run voidedPassBlocksMergeTest =
    M::init
    .then(M::mv("save", "A"))
    .then(M::mv("launch", "A"))
    .then(M::mv("save", "B"))
    .then(M::mv("launch", "B"))
    .then(M::mv("pass", "A"))
    .then(M::mv("pass", "B"))
    .then(M::mv("save", "J"))
    .then(M::mv("launch", "J"))
    .then(M::mv("pass", "J"))
    .then(M::mv("save", "T"))
    .then(M::mv("launch", "T"))
    .then(M::mv("save", "R"))
    .then(M::mv("launch", "R"))
    .then(M::mv("pass", "T"))
    .then(M::mv("pass", "R"))
    .then(M::voidAs("T"))
    .expect(M::p2 and not(M::canMove(M::s, { kind: "save", task: "M" })))

  run stalePassBlocksMergeTest =
    M::init
    .then(M::mv("save", "A"))
    .then(M::mv("launch", "A"))
    .then(M::mv("save", "B"))
    .then(M::mv("launch", "B"))
    .then(M::mv("pass", "A"))
    .then(M::mv("pass", "B"))
    .then(M::mv("save", "J"))
    .then(M::mv("launch", "J"))
    .then(M::mv("pass", "J"))
    .then(M::mv("save", "T"))
    .then(M::mv("launch", "T"))
    .then(M::mv("save", "R"))
    .then(M::mv("launch", "R"))
    .then(M::mv("pass", "T"))
    .then(M::failAs("R", Set("A")))
    .then(M::mv("settle", "R"))
    .then(M::mv("advance", "R"))
    .then(M::mv("save", "A"))
    .then(M::mv("launch", "A"))
    .then(M::mv("pass", "A"))
    .then(M::mv("advance", "J"))
    .then(M::mv("save", "J"))
    .then(M::mv("launch", "J"))
    .then(M::mv("pass", "J"))
    .then(M::mv("save", "R"))
    .then(M::mv("launch", "R"))
    .then(M::mv("pass", "R"))
    .expect(M::p2 and not(M::canMove(M::s, { kind: "save", task: "M" })))

  run lateReportKeepsCurrentTest =
    M::init
    .then(M::mv("save", "A"))
    .then(M::mv("launch", "A"))
    .then(M::mv("save", "B"))
    .then(M::mv("launch", "B"))
    .then(M::mv("pass", "A"))
    .then(M::mv("pass", "B"))
    .then(M::mv("save", "J"))
    .then(M::mv("launch", "J"))
    .then(M::mv("pass", "J"))
    .then(M::mv("save", "T"))
    .then(M::mv("launch", "T"))
    .then(M::mv("save", "R"))
    .then(M::mv("launch", "R"))
    .then(M::mv("pass", "T"))
    .then(M::mv("pass", "R"))
    .then(M::voidAs("T"))
    .then(M::mv("advance", "T"))
    .then(M::mv("save", "T"))
    .then(M::mv("launch", "T"))
    .then(M::mv("pass", "T"))
    .then(M::redeliverAs("T"))
    .expect(M::p4)

  run secondFailureReachesReopenedRoundTest =
    M::init
    .then(M::mv("save", "A"))
    .then(M::mv("launch", "A"))
    .then(M::mv("save", "B"))
    .then(M::mv("launch", "B"))
    .then(M::mv("pass", "A"))
    .then(M::mv("pass", "B"))
    .then(M::mv("save", "J"))
    .then(M::mv("launch", "J"))
    .then(M::mv("pass", "J"))
    .then(M::mv("save", "T"))
    .then(M::mv("launch", "T"))
    .then(M::mv("save", "R"))
    .then(M::mv("launch", "R"))
    .then(M::failAs("T", Set("A")))
    .then(M::mv("settle", "T"))
    .then(M::failAs("R", Set("A")))
    .then(M::mv("settle", "R"))
    .expect(M::p4 and M::s.round.get("A") == 1)

  run voidAfterStartRefusedTest =
    M::init
    .then(M::mv("save", "A"))
    .then(M::mv("launch", "A"))
    .then(M::mv("save", "B"))
    .then(M::mv("launch", "B"))
    .then(M::mv("pass", "A"))
    .then(M::mv("pass", "B"))
    .then(M::mv("save", "J"))
    .then(M::mv("launch", "J"))
    .then(M::mv("pass", "J"))
    .then(M::mv("save", "T"))
    .then(M::mv("launch", "T"))
    .then(M::mv("save", "R"))
    .then(M::mv("launch", "R"))
    .then(M::mv("pass", "T"))
    .then(M::mv("pass", "R"))
    .then(M::mv("save", "M"))
    .then(M::mv("launch", "M"))
    .then(M::voidAs("T"))
    .then(M::mv("pass", "M"))
    .expect(M::p2 and not(M::s.merged) and M::p3)
}

module task_graph_test_no_r7 {
  import task_graph(RULES = Set("R1", "R2", "R3", "R4", "R5", "R6", "MC"), MAX_FAULTS = 3) as M from "./task_graph"

  run toldPassStillBlockedTest =
    M::init
    .then(M::mv("save", "A"))
    .then(M::mv("launch", "A"))
    .then(M::mv("save", "B"))
    .then(M::mv("launch", "B"))
    .then(M::mv("pass", "A"))
    .then(M::mv("pass", "B"))
    .then(M::mv("save", "J"))
    .then(M::mv("launch", "J"))
    .then(M::mv("pass", "J"))
    .then(M::mv("save", "T"))
    .then(M::mv("launch", "T"))
    .then(M::mv("save", "R"))
    .then(M::mv("launch", "R"))
    .then(M::failAs("R", Set("A")))
    .then(M::mv("settle", "R"))
    .then(M::mv("pass", "T"))
    .then(M::mv("advance", "R"))
    .then(M::mv("save", "A"))
    .then(M::mv("launch", "A"))
    .then(M::mv("pass", "A"))
    .then(M::mv("advance", "J"))
    .then(M::mv("save", "J"))
    .then(M::mv("launch", "J"))
    .then(M::mv("pass", "J"))
    .then(M::mv("save", "R"))
    .then(M::mv("launch", "R"))
    .then(M::mv("pass", "R"))
    .expect(M::p2 and not(M::canMove(M::s, { kind: "save", task: "M" })) and M::canMove(M::s, { kind: "advance", task: "T" }))
}

module task_graph_test_no_mc {
  import task_graph(RULES = Set("R1", "R2", "R3", "R4", "R5", "R6", "R7"), MAX_FAULTS = 3) as M from "./task_graph"

  run voidAfterStartMergesTest =
    M::init
    .then(M::mv("save", "A"))
    .then(M::mv("launch", "A"))
    .then(M::mv("save", "B"))
    .then(M::mv("launch", "B"))
    .then(M::mv("pass", "A"))
    .then(M::mv("pass", "B"))
    .then(M::mv("save", "J"))
    .then(M::mv("launch", "J"))
    .then(M::mv("pass", "J"))
    .then(M::mv("save", "T"))
    .then(M::mv("launch", "T"))
    .then(M::mv("save", "R"))
    .then(M::mv("launch", "R"))
    .then(M::mv("pass", "T"))
    .then(M::mv("pass", "R"))
    .then(M::mv("save", "M"))
    .then(M::mv("launch", "M"))
    .then(M::voidAs("T"))
    .then(M::mv("pass", "M"))
    .expect(not(M::p2))
}
